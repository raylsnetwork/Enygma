package server

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/sys/unix"
)

var errRegistrySpendBudgetExhausted = errors.New("registry spend budget exhausted")

// registrySpendBudget is an append-only ledger of maximum transaction-cost
// reservations. It is shared by both standalone registry routes. Each record is
// synced before signing, and an advisory file lock makes the cumulative limit
// hold across concurrent relayer processes using the same ledger.
type registrySpendBudget struct {
	mu             sync.Mutex
	path           string
	limitWei       *big.Int
	reservationWei *big.Int
}

type registrySpendRecord struct {
	Route       string `json:"route"`
	ReservedWei string `json:"reservedWei"`
	RecordedAt  string `json:"recordedAt"`
}

func newRegistrySpendBudget(path string, limitWei, reservationWei *big.Int) *registrySpendBudget {
	return &registrySpendBudget{
		path:           path,
		limitWei:       new(big.Int).Set(limitWei),
		reservationWei: new(big.Int).Set(reservationWei),
	}
}

// reserve appends and syncs one conservative reservation before a registry
// transaction is signed. Reservations are never refunded: a send failure or
// process crash can reduce availability, but can never reopen spent capacity.
func (b *registrySpendBudget) reserve(route string) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	f, err := os.OpenFile(b.path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("open registry spend ledger: %w", err)
	}
	defer f.Close()
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX); err != nil {
		return fmt.Errorf("lock registry spend ledger: %w", err)
	}
	defer func() { _ = unix.Flock(int(f.Fd()), unix.LOCK_UN) }()

	spent := new(big.Int)
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		var record registrySpendRecord
		if err := json.Unmarshal(scanner.Bytes(), &record); err != nil {
			return fmt.Errorf("invalid registry spend ledger record: %w", err)
		}
		reserved, ok := new(big.Int).SetString(record.ReservedWei, 10)
		if !ok || reserved.Sign() <= 0 {
			return fmt.Errorf("invalid registry spend ledger reservation %q", record.ReservedWei)
		}
		spent.Add(spent, reserved)
		if spent.Cmp(b.limitWei) > 0 {
			return fmt.Errorf("registry spend ledger exceeds configured limit")
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read registry spend ledger: %w", err)
	}
	if new(big.Int).Add(spent, b.reservationWei).Cmp(b.limitWei) > 0 {
		return errRegistrySpendBudgetExhausted
	}

	record, err := json.Marshal(registrySpendRecord{
		Route:       route,
		ReservedWei: b.reservationWei.String(),
		RecordedAt:  time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		return fmt.Errorf("encode registry spend reservation: %w", err)
	}
	if _, err := f.Seek(0, io.SeekEnd); err != nil {
		return fmt.Errorf("seek registry spend ledger: %w", err)
	}
	record = append(record, '\n')
	if n, err := f.Write(record); err != nil {
		return fmt.Errorf("write registry spend ledger: %w", err)
	} else if n != len(record) {
		return io.ErrShortWrite
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("sync registry spend ledger: %w", err)
	}
	return nil
}

func (h *Handler) requireRegistrySponsorship(c *gin.Context) bool {
	if h.registryBudget == nil || h.registryAuth == nil || h.registryAuth.GasPrice == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{
			"error": "registry sponsorship disabled — set RELAYER_REGISTRY_SPEND_LIMIT_WEI and RELAYER_REGISTRY_GAS_PRICE_WEI",
		})
		return false
	}
	return true
}

func (h *Handler) reserveRegistrySpend(c *gin.Context, claimKeys []string, route string) bool {
	if err := h.registryBudget.reserve(route); err != nil {
		h.release(claimKeys)
		if errors.Is(err, errRegistrySpendBudgetExhausted) {
			c.JSON(http.StatusTooManyRequests, gin.H{"error": "registry sponsorship budget exhausted"})
			return false
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "registry sponsorship budget unavailable"})
		return false
	}
	return true
}
