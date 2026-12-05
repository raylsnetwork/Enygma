package server

import (
	"bytes"
	"container/list"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"enygma_retail_payments/relayer/config"

	"github.com/gin-gonic/gin"
	"golang.org/x/time/rate"
)

// This cap leaves headroom above the largest bodies measured in the retail
// and shield suites.
const maxRequestBodyBytes = 256 * 1024

const (
	// Keep attacker-influenced limiter state bounded while retaining active
	// peers long enough for the per-IP rate to remain effective.
	maxIPLimiterEntries = 4096
	ipLimiterTTL        = 10 * time.Minute
	// Group IPv6 privacy addresses by the standard subnet boundary so rotating
	// interface identifiers cannot create distinct limiter identities.
	ipv6LimiterBits = 64
)

type ipLimiterEntry struct {
	key      string
	limiter  *rate.Limiter
	lastSeen time.Time
}

type rateLimitDecision uint8

const (
	rateLimitAllowed rateLimitDecision = iota
	rateLimitGlobal
	rateLimitPerIP
)

type ipLimiterStore struct {
	mu         sync.Mutex
	m          map[string]*list.Element
	lru        *list.List
	maxEntries int
	ttl        time.Duration
	now        func() time.Time
}

func newIPLimiterStore(maxEntries int, ttl time.Duration) *ipLimiterStore {
	if maxEntries <= 0 || ttl <= 0 {
		panic("IP limiter store requires a positive capacity and TTL")
	}
	return &ipLimiterStore{
		m:          make(map[string]*list.Element),
		lru:        list.New(),
		maxEntries: maxEntries,
		ttl:        ttl,
		now:        time.Now,
	}
}

func (s *ipLimiterStore) get(key string) *rate.Limiter {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now()
	if entry, ok := s.getLive(key, now); ok {
		return entry.limiter
	}
	s.removeExpired(now)
	return s.add(key, now)
}

func (s *ipLimiterStore) allow(key string, globalLimiter *rate.Limiter) rateLimitDecision {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now()
	// Preserve the existing behavior that a known peer rejected by its own
	// limiter does not consume global capacity.
	if entry, ok := s.getLive(key, now); ok {
		if !entry.limiter.Allow() {
			return rateLimitPerIP
		}
		if !globalLimiter.Allow() {
			return rateLimitGlobal
		}
		return rateLimitAllowed
	}

	s.removeExpired(now)
	// An unseen identity cannot allocate state until global admission succeeds.
	if !globalLimiter.Allow() {
		return rateLimitGlobal
	}
	if !s.add(key, now).Allow() {
		return rateLimitPerIP
	}
	return rateLimitAllowed
}

func (s *ipLimiterStore) getLive(key string, now time.Time) (*ipLimiterEntry, bool) {
	element, ok := s.m[key]
	if !ok {
		return nil, false
	}
	entry := element.Value.(*ipLimiterEntry)
	if now.Sub(entry.lastSeen) >= s.ttl {
		s.remove(element)
		return nil, false
	}
	entry.lastSeen = now
	s.lru.MoveToFront(element)
	return entry, true
}

func (s *ipLimiterStore) removeExpired(now time.Time) {
	for element := s.lru.Back(); element != nil; {
		entry := element.Value.(*ipLimiterEntry)
		if now.Sub(entry.lastSeen) < s.ttl {
			break
		}
		previous := element.Prev()
		s.remove(element)
		element = previous
	}
}

func (s *ipLimiterStore) add(key string, now time.Time) *rate.Limiter {
	if len(s.m) >= s.maxEntries {
		s.remove(s.lru.Back())
	}

	entry := &ipLimiterEntry{
		key:      key,
		limiter:  rate.NewLimiter(rate.Limit(5), 10),
		lastSeen: now,
	}
	s.m[key] = s.lru.PushFront(entry)
	return entry.limiter
}

func (s *ipLimiterStore) remove(element *list.Element) {
	entry := element.Value.(*ipLimiterEntry)
	delete(s.m, entry.key)
	s.lru.Remove(element)
}

func clientIPLimiterKey(ip string) (string, bool) {
	addr, err := netip.ParseAddr(ip)
	if err != nil || addr.Zone() != "" {
		return "", false
	}
	addr = addr.Unmap()
	if addr.Is4() {
		return "4:" + addr.String(), true
	}
	prefix := netip.PrefixFrom(addr, ipv6LimiterBits).Masked()
	return "6:" + prefix.String(), true
}

// rateLimitMiddleware enforces both the global and per-IP rate limits.
// Returns HTTP 429 if either limit is exceeded.
func rateLimitMiddleware(globalLimiter *rate.Limiter, ipLimiters *ipLimiterStore) gin.HandlerFunc {
	return func(c *gin.Context) {
		key, ok := clientIPLimiterKey(c.ClientIP())
		if !ok {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "invalid client IP"})
			return
		}
		switch ipLimiters.allow(key, globalLimiter) {
		case rateLimitGlobal:
			c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{"error": "global rate limit exceeded"})
			return
		case rateLimitPerIP:
			c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{"error": "per-IP rate limit exceeded"})
			return
		}
		c.Next()
	}
}

// New creates the gin engine with all relayer routes attached.
func New(cfg *config.Config) (*gin.Engine, error) {
	h, err := NewHandler(cfg)
	if err != nil {
		return nil, err
	}

	return newRouter(cfg, h)
}

func newRouter(cfg *config.Config, h *Handler) (*gin.Engine, error) {
	r := gin.Default()
	if err := r.SetTrustedProxies(cfg.TrustedProxies); err != nil {
		return nil, fmt.Errorf("invalid RELAYER_TRUSTED_PROXIES: %w", err)
	}
	// Preserve the relayer limits of 20 requests/s globally (burst 30)
	// and 5 requests/s per IP (burst 10).
	globalLimiter := rate.NewLimiter(20, 30)
	ipLimiters := newIPLimiterStore(maxIPLimiterEntries, ipLimiterTTL)

	// /health and /relay/info are public — no auth required.
	r.GET("/health", h.health)
	r.GET("/relay/info", h.Info)

	// All /relay/* routes require a valid Bearer token and are rate-limited.
	relay := r.Group("/relay", bearerAuth(cfg.APIKey), rateLimitMiddleware(globalLimiter, ipLimiters), limitBody)
	{
		relay.POST("/payment", h.RelayPayment)
		relay.POST("/channel_payment", h.RelayChannelPayment)
		relay.POST("/payment_relayer_fee", h.RelayPaymentRelayerFee)
		relay.POST("/payment_usdr_fee", h.RelayPaymentUsdrFee)
		relay.POST("/channel_payment_relayer_fee", h.RelayChannelPaymentRelayerFee)
		relay.POST("/channel_payment_usdr_fee", h.RelayChannelPaymentUsdrFee)
		relay.POST("/partial_withdraw", h.RelayPartialWithdraw)
		relay.POST("/tag", h.RelayTag)
		relay.POST("/channel", h.RelayChannel)
	}

	return r, nil
}

// limitBody rejects oversized bodies before JSON decoding, including trailing
// bytes that a decoder could leave unread after the first JSON value.
func limitBody(c *gin.Context) {
	body := http.MaxBytesReader(c.Writer, c.Request.Body, maxRequestBodyBytes)
	data, err := io.ReadAll(body)
	if err != nil {
		status := http.StatusBadRequest
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			status = http.StatusRequestEntityTooLarge
		}
		c.AbortWithStatusJSON(status, gin.H{"error": http.StatusText(status)})
		return
	}
	c.Request.Body = io.NopCloser(bytes.NewReader(data))
	c.Next()
}

// bearerAuth returns a gin middleware that enforces Bearer token authentication.
//
// Every request to a protected route must include:
//
//	Authorization: Bearer <token>
//
// Responds with 401 if the header is missing or the token does not match.
// Responds with 403 if the token format is valid but the value is wrong.
func bearerAuth(expectedToken string) gin.HandlerFunc {
	return func(c *gin.Context) {
		authHeader := c.GetHeader("Authorization")
		if authHeader == "" {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
				"error": "Authorization header is required",
			})
			return
		}

		parts := strings.SplitN(authHeader, " ", 2)
		if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
				"error": "Authorization header must use Bearer scheme: Authorization: Bearer <token>",
			})
			return
		}

		token := parts[1]
		if subtle.ConstantTimeCompare([]byte(token), []byte(expectedToken)) != 1 {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
				"error": "invalid token",
			})
			return
		}

		c.Next()
	}
}
