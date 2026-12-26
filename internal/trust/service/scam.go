package service

import (
	"context"
	"time"
	"uuid"

	"github.com/shopnexus/server/internal/trust/domain"
)

// FactSource tells which fact signals hold at now for the suspect of a
// window.
type FactSource interface {
	Signals(ctx context.Context, suspect uuid.UUID, w domain.Window, now time.Time) ([]domain.Signal, error)
}
