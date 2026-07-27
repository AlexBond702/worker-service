package eorder

import (
	"context"
	"fmt"

	"github.com/AlexBond702/worker-service/internal/app/entity"
	ehandler "github.com/AlexBond702/worker-service/internal/app/handler/event"
	"github.com/AlexBond702/worker-service/internal/pkg/broker"
	"github.com/rs/zerolog/log"
)

type handler struct{}

func NewHandler() ehandler.OrderCreated {
	return &handler{}
}

func (h *handler) CallbackOrderCreated(ctx context.Context,
	ev *entity.EventOrderCreated, headers []broker.Header,
) error {
	log.Info().Ctx(ctx).EmbedObject(ev).Msg("message received order.created")
	if ev.OrderGUID == "" {
		return broker.NotCriticalError(fmt.Errorf("order_guid is empty"))
	}
	return nil
}
