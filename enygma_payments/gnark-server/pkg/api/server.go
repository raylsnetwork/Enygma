package api

import (
	"net/http"

	"enygma_payments/gnark-server/config"
	"enygma_payments/gnark-server/pkg/circuits/burn"
	"enygma_payments/gnark-server/pkg/circuits/deposit"
	"enygma_payments/gnark-server/pkg/circuits/enygma"
	"enygma_payments/gnark-server/pkg/circuits/enygma_fee"
	"enygma_payments/gnark-server/pkg/circuits/usdr"
	"enygma_payments/gnark-server/pkg/circuits/withdraw"
	"enygma_payments/gnark-server/utils"
	"github.com/gin-gonic/gin"

	"enygma_gnark_shared/proverhttp"
)

// maxRequestBodyBytes bounds every request body read by the proving
// server (Fix M-08: "no MaxBytesReader anywhere; only
// len(req.PublicSignal) > 80 was checked" — and that check ran only
// after the whole body was already read). A genuine proof request is a
// few KB of decimal-string fields; 512KiB is generous headroom over that
// while still bounding the worst case.
const maxRequestBodyBytes = 512 * 1024

// NewServer wires the proof routes, with gnark's logger off so that a failed
// proof logs no witness value.
func NewServer(cfg *config.Config) *gin.Engine {
	proverhttp.SilenceGnarkLog()
	r := newProofRouter(usdr.NewHandler(cfg.UsdrPk, cfg.UsdrVk))

	r.POST("/proof/enygma", enygma.NewHandler(cfg.EnygmaPk, cfg.EnygmaVk))
	r.POST("/proof/enygma_fee", enygma_fee.NewHandler(cfg.EnygmaFeePk, cfg.EnygmaFeeVk))
	// Fix M-16: was six routes (/proof/withdraw/1..6) for one constraint
	// system — see config.Config.WithdrawPk6's doc comment. Only /6 was
	// ever reachable through Enygma.sol's withdraw() (which forces
	// commitmentDeltas.length == DEFAULT_SIZE == 6), so it's the one kept.
	r.POST("/proof/withdraw/6", withdraw.NewHandler(cfg.WithdrawPk6, cfg.WithdrawVk6))
	r.POST("/proof/deposit", deposit.NewHandler(cfg.DepositPk, cfg.DepositVk))
	r.POST("/proof/burn", burn.NewHandler(cfg.BurnPk, cfg.BurnVk))
	return r
}

// maxBodySize wraps every request body in http.MaxBytesReader so a caller
// cannot force the server to buffer an unbounded body into memory before
// gin's JSON binding even runs (Fix M-08).
func maxBodySize(n int64) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, n)
		c.Next()
	}
}

// requireJSONContentType answers 415 to a request that is not
// application/json (proverhttp.RequireJSON says why).
func requireJSONContentType() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !proverhttp.RequireJSON(c.Writer, c.Request) {
			c.Abort()
			return
		}
		c.Next()
	}
}

func newProofRouter(usdrHandler gin.HandlerFunc) *gin.Engine {
	r := gin.Default()
	r.Use(maxBodySize(maxRequestBodyBytes))
	r.Use(requireJSONContentType())
	r.POST("/proof/usdr", requireProveSlot, usdrHandler)
	return r
}

func requireProveSlot(c *gin.Context) {
	if !utils.ProveLimiter.Acquire() {
		c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": "proving server is busy, try again shortly"})
		return
	}
	defer utils.ProveLimiter.Release()
	c.Next()
}
