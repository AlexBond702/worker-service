package builder

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"reflect"
	"sync"
	"syscall"

	"github.com/AlexBond702/worker-service/internal/app/client/fixer"
	"github.com/AlexBond702/worker-service/internal/app/config"
	"github.com/AlexBond702/worker-service/internal/app/entity"
	eorder "github.com/AlexBond702/worker-service/internal/app/handler/event/order"
	"github.com/AlexBond702/worker-service/internal/app/processor"
	eprocessor "github.com/AlexBond702/worker-service/internal/app/processor/event"
	rprocessor "github.com/AlexBond702/worker-service/internal/app/processor/http"
	mmonitor "github.com/AlexBond702/worker-service/internal/app/processor/monitor"
	"github.com/AlexBond702/worker-service/internal/app/repository"
	rcredis "github.com/AlexBond702/worker-service/internal/app/repository/conn/redis"
	rcurrency "github.com/AlexBond702/worker-service/internal/app/repository/currency"
	"github.com/AlexBond702/worker-service/internal/app/service"
	scurrency "github.com/AlexBond702/worker-service/internal/app/service/currency"
	sdelivery "github.com/AlexBond702/worker-service/internal/app/service/delivery"
	"github.com/AlexBond702/worker-service/internal/app/util"
	"github.com/AlexBond702/worker-service/internal/pkg/broker"
	codec "github.com/AlexBond702/worker-service/internal/pkg/broker/codec"
	"github.com/AlexBond702/worker-service/internal/pkg/constant"
	"github.com/AlexBond702/worker-service/internal/pkg/http/httph"
	"github.com/rs/zerolog/log"
	"github.com/urfave/cli/v2"
	"go.opentelemetry.io/contrib/instrumentation/github.com/gorilla/mux/otelmux"
)

// Builder — структура для сборки зависимостей приложения.
// Использует паттерн Builder для последовательной инициализации компонентов.
type Builder struct {
	cCtx *cli.Context
	ctx  context.Context
	wg   sync.WaitGroup
	err  error

	// Процессоры
	processors []processor.Processor

	// HTTP middleware (OpenTelemetry, NewRelic, и др.)
	middlewares []httph.Middleware

	// Kafka-клиент (общий producer + фабрика consumer groups)
	kafkaClient *broker.KafkaClient

	busOrderCreated            broker.Bus[entity.EventOrderCreated]
	busOrderDeliveryCalculated broker.Bus[entity.EventOrderDeliveryCalculated]

	connRedis *rcredis.Client

	clientFixer *fixer.Client

	repoCurrencyRate repository.CurrencyRate

	currencyService service.Currency
	deliveryService service.Delivery

	// TODO: добавить зависимости по мере появления (repositories, services, handlers, monitors).
}

// NewBuilder создаёт новый Builder и настраивает обработку сигналов OS.
// При получении SIGINT/SIGTERM контекст будет отменён.
func NewBuilder(cCtx *cli.Context) *Builder {
	b := Builder{cCtx: cCtx}
	var cancelFunc func()
	b.ctx, cancelFunc = context.WithCancel(context.Background())

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)

	go b.waitForSignal(sig, cancelFunc)

	return &b
}

////////////////////////////////////////////////////////////////////////////////
///// CONFIG ///////////////////////////////////////////////////////////////////
////////////////////////////////////////////////////////////////////////////////

// BuildConfig загружает конфигурацию из .env и переменных окружения.
// Можно передать injectors для модификации конфига после загрузки.
func (b *Builder) BuildConfig(injectors ...func(c *config.Config)) {
	b.buildConfig(config.LoadArgs{}, injectors)
}

func (b *Builder) buildConfig(args config.LoadArgs, injectors []func(c *config.Config)) {
	if b.err != nil {
		return
	}

	// Определяем формат логов из CLI флага
	if b.cCtx != nil && b.cCtx.Bool("no-json") {
		args.EnableSimpleLog = true
	}
	args.Output = os.Stdout

	config.Load(args)

	// Применяем injectors
	for _, injector := range injectors {
		if injector != nil {
			injector(&config.Root)
		}
	}
}

////////////////////////////////////////////////////////////////////////////////
///// HANDLERS /////////////////////////////////////////////////////////////////
////////////////////////////////////////////////////////////////////////////////

// TODO: добавить методы BuildHandlerXxx по мере появления handlers.

////////////////////////////////////////////////////////////////////////////////
///// BROKER ///////////////////////////////////////////////////////////////////
////////////////////////////////////////////////////////////////////////////////

// BuildBrokerKafka создаёт общий Kafka-клиент и регистрирует его закрытие на shutdown.
// Шину под конкретное событие (broker.NewBus[Event]) создавайте уже в сервисе.
func (b *Builder) BuildBrokerKafka() {
	b.exec(func(b *Builder) {
		cfg := config.Root.Broker.Kafka

		client, err := broker.NewKafkaClient(broker.KafkaConfig{
			Addresses:     cfg.Addresses,
			ConsumerGroup: cfg.ConsumerGroup,
			ClientID:      cfg.ClientID,
		})
		if err != nil {
			b.err = fmt.Errorf("init kafka client: %w", err)
			return
		}
		b.kafkaClient = client

		b.processors = append(b.processors, processor.ProcessorFunc(func(ctx context.Context, wg *sync.WaitGroup) {
			processor.WatchForShutdown(ctx, wg, util.CloserFunc(client.Close))
		}))
	})
}

func (b *Builder) BuildConsumerOrderCreated() {
	b.exec(func(b *Builder) {
		cfg := config.Root.Broker.Kafka

		topic := cfg.ModelOrder.Created.Topic
		group := broker.Coalesce(cfg.ModelOrder.Created.ConsumerGroup, cfg.ConsumerGroup)
		codecJSON := codec.NewCodecJson[entity.EventOrderCreated]()

		bus, err := broker.NewBus[entity.EventOrderCreated](b.kafkaClient, codecJSON, topic, group)
		if err != nil {
			b.err = fmt.Errorf("failed to create bus: %w", err)
			return
		}
		b.busOrderCreated = bus

		handler := eorder.NewHandler(b.deliveryService, b.busOrderDeliveryCalculated)
		b.processors = append(b.processors, eprocessor.NewOrderCreatedEventsCatcher(handler, b.busOrderCreated))
	}, b.kafkaClient, b.deliveryService, b.busOrderDeliveryCalculated)
}

func (b *Builder) BuildBusOrderDeliveryCalculated() {
	b.exec(func(b *Builder) {
		cfg := config.Root.Broker.Kafka
		topik := cfg.ModelOrder.DeliveryCalculated.Topic
		codecJSON := codec.NewCodecJson[entity.EventOrderDeliveryCalculated]()

		bus, err := broker.NewBus[entity.EventOrderDeliveryCalculated](
			b.kafkaClient, codecJSON, topik, cfg.ConsumerGroup,
		)
		if err != nil {
			b.err = err
			return
		}
		b.busOrderDeliveryCalculated = bus
	}, b.kafkaClient)
}

////////////////////////////////////////////////////////////////////////////////
///// MONITORS /////////////////////////////////////////////////////////////////
////////////////////////////////////////////////////////////////////////////////

// BuildMonitorOpenTelemetry инициализирует TracerProvider (если включён в конфиге)
// и добавляет otelmux-middleware в HTTP-цепочку.
func (b *Builder) BuildMonitorOpenTelemetry() {
	cfg := config.Root.Monitor.OpenTelemetry
	if !cfg.Enabled {
		log.Warn().Msg("OpenTelemetry выключен в конфиге")
		return
	}

	b.exec(func(b *Builder) {
		proc, err := mmonitor.NewOpenTelemetryController(b.ctx, config.Root.Monitor.Environment, cfg)
		if err != nil {
			b.err = fmt.Errorf("init OpenTelemetry: %w", err)
			return
		}
		b.processors = append(b.processors, proc)

		b.middlewares = append(b.middlewares, otelmux.Middleware(
			constant.AppName,
			otelmux.WithFilter(func(r *http.Request) bool {
				return !util.IsFilteredHttpRoute(r)
			}),
		))
	})
}

////////////////////////////////////////////////////////////////////////////////
///// PROCESSORS ///////////////////////////////////////////////////////////////
////////////////////////////////////////////////////////////////////////////////

// BuildProcHttp создаёт и добавляет HTTP процессор (служебные маршруты: health и пр.).
func (b *Builder) BuildProcHttp() {
	b.exec(func(b *Builder) {
		cfg := config.Root.Processor.WebServer
		proc := rprocessor.NewHTTP(b.middlewares, cfg)
		b.processors = append(b.processors, proc)
	})
}

func (b *Builder) BuildClientFixer() {
	b.exec(func(b *Builder) {
		client := fixer.NewClient(config.Root.Client.Fixer)

		b.clientFixer = client
	})
}

func (b *Builder) BuildConnRedis() {
	b.exec(func(b *Builder) {
		conn, err := rcredis.NewClient(b.ctx, config.Root.Repository.Redis)
		if err != nil {
			b.err = fmt.Errorf("init redis conn: %w", err)
			return
		}
		b.connRedis = conn
	})
}

func (b *Builder) BuildRepoCurrencyRate() {
	b.exec(func(b *Builder) {
		repo := rcurrency.NewRepoFromRedis(b.connRedis.Client, config.Root.Client.Fixer.CacheTTL)

		b.repoCurrencyRate = repo
	}, b.connRedis)
}

func (b *Builder) BuildServiceCurrency() {
	b.exec(func(b *Builder) {
		srv := scurrency.NewService(b.clientFixer, b.repoCurrencyRate)
		b.currencyService = srv
	}, b.clientFixer, b.repoCurrencyRate)
}

func (b *Builder) BuildServiceDelivery() {
	b.exec(func(b *Builder) {
		srv := sdelivery.NewService(b.currencyService)
		b.deliveryService = srv
	}, b.currencyService)
}

////////////////////////////////////////////////////////////////////////////////
///// RUN //////////////////////////////////////////////////////////////////////
////////////////////////////////////////////////////////////////////////////////

// Run запускает все подготовленные процессоры и ожидает их завершения.
func (b *Builder) Run() {
	if b.err != nil {
		log.Fatal().Err(b.err).Msg("Ошибка при инициализации приложения")
	}

	log.Info().Msg("Приложение инициализировано")
	defer log.Info().Msg("Приложение завершено, до свидания!")

	for _, proc := range b.processors {
		proc.StartAsync(b.ctx, &b.wg)
	}

	b.wg.Wait()
}

////////////////////////////////////////////////////////////////////////////////
///// INTERNAL /////////////////////////////////////////////////////////////////
////////////////////////////////////////////////////////////////////////////////

// waitForSignal ожидает сигнал и вызывает cancelFunc.
func (b *Builder) waitForSignal(sig chan os.Signal, cancelFunc func()) {
	gotSig := <-sig
	log.Info().Str("sig", gotSig.String()).Msg("Запрошено завершение")
	cancelFunc()
}

// exec выполняет callback только если:
// - нет предыдущих ошибок
// - контекст не отменён
// - все requiredArgs не nil/zero
func (b *Builder) exec(cb func(b *Builder), requiredArgs ...any) {
	if b.err != nil || b.ctx.Err() != nil {
		return
	}

	for _, requiredArg := range requiredArgs {
		rv := reflect.ValueOf(requiredArg)
		if rv.Type().Kind() == reflect.Struct || !rv.IsZero() {
			continue
		}

		b.err = fmt.Errorf("BUG: required %s, but empty", rv.Type().String())
		return
	}

	cb(b)
}
