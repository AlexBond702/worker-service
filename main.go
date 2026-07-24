package main

import (
	"fmt"
	"os"

	"github.com/AlexBond702/worker-service/cmd"
	msentry "github.com/AlexBond702/worker-service/internal/app/monitor/sentry"
	"github.com/AlexBond702/worker-service/internal/pkg/constant"
	"github.com/urfave/cli/v2"
)

func main() {
	app := &cli.App{
		Name:    constant.AppName,
		Version: constant.Version,
		Usage:   "MoM Boilerplate V2 — шаблон Go сервиса",
		Commands: []*cli.Command{
			cmd.WebServer(),
			cmd.SubscribeOrderCreated(),
		},
		Flags: []cli.Flag{
			&cli.BoolFlag{
				Name:  "no-json",
				Usage: "Человеко-читаемый формат логов вместо JSON",
			},
		},
	}

	defer msentry.Flush()

	if err := app.Run(os.Args); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
	}
}
