package eorder

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/AlexBond702/worker-service/internal/app/entity"
	ehandler "github.com/AlexBond702/worker-service/internal/app/handler/event"
	"github.com/AlexBond702/worker-service/internal/app/service"
	"github.com/AlexBond702/worker-service/internal/pkg/broker"
	"github.com/rs/zerolog/log"
)

type handler struct {
	delivery service.Delivery
	bus      broker.Bus[entity.EventOrderDeliveryCalculated]
}

func NewHandler(delivery service.Delivery, bus broker.Bus[entity.EventOrderDeliveryCalculated]) ehandler.OrderCreated {
	return &handler{
		delivery: delivery,
		bus:      bus,
	}
}

func (h *handler) CallbackOrderCreated(ctx context.Context,
	ev *entity.EventOrderCreated, _ []broker.Header,
) error {
	log.Info().Ctx(ctx).EmbedObject(ev).Msg("message received order.created")
	if ev.OrderGUID == "" {
		return broker.NotCriticalError(fmt.Errorf("order_guid is empty"))
	}

	price, err := h.delivery.Calculate(ctx, ev.Currency)
	if err != nil {
		if errors.Is(err, entity.ErrFixerCurrencyNotFound) {
			return broker.NotCriticalError(err)
		}
		return fmt.Errorf("price failed to calculate: %w", err)
	}
	deliveryOrder := &entity.EventOrderDeliveryCalculated{
		OrderGUID:     ev.OrderGUID,
		DeliveryPrice: price,
		Currency:      ev.Currency,
		CalculatedAt:  time.Now().UTC().Format(time.RFC3339),
	}
	if err := h.bus.Send(ctx,
		deliveryOrder,
		entity.BrokerHeaderOrderDeliveryCalculatedType(),
		entity.BrokerHeaderOrderDeliveryCalculatedEventID()); err != nil {
		return fmt.Errorf("publish не удался, переобработаем позже: %w", err)
	}

	log.Info().
		Ctx(ctx).
		EmbedObject(deliveryOrder).
		Msg("Опубликовано событие order.delivery.calculated")

	return nil
}
