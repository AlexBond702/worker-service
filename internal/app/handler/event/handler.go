package ehandler

import (
	"context"

	"github.com/AlexBond702/worker-service/internal/app/entity"
	"github.com/AlexBond702/worker-service/internal/pkg/broker"
)

type (
	OrderCreated interface {
		CallbackOrderCreated(ctx context.Context,
			ev *entity.EventOrderCreated, headers []broker.Header) error
	}
)
