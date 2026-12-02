# Go development

Use the `golang-how-to` skill for Go tasks and load the relevant Go skills.
Keep small packages and manual constructor injection. The owner user ID is deliberately hardcoded.
Never allow AI output to mutate tasks without confirmation of a stored proposal.
Telegram traffic uses the standard Go HTTP client; do not add application proxy configuration.
Run `go test ./...` and `go vet ./...` after behavior changes.

# Project requirements

The Go module is github.com/qrave1/atlas. Tasks, epics, plans, and reminders are stored locally in SQLite. Do not add third-party calendar or task integrations.
Use github.com/caarlos0/env/v11 for configuration.
Dockerfile, docker-compose.yml, and the GHCR build workflow follow qrave1/sozvon, adapted for Atlas.
Ask the owner before adopting additional code or architecture practices from qrave1/sozvon.

Owner-approved conventions: group Config into Telegram, AI, Database and expose config.New().
Use urfave/cli/v3 with one Atlas binary that starts Atlas by default.
Keep database/sql; do not introduce GORM or another ORM.

# Developing tools

A module is a Go package in `internal/tools/<name>`. Group related operations in one module. To extend an existing module, add a handler and register it in its `Register` method. To start a new module, follow the example below.

1. Create `internal/tools/ping/module.go` using this minimal read-only example. Replace the package, route and reply with your feature. Pass any required storage or clients through the constructor.
2. Import the package in `internal/app/atlas.go` and change `core.New(plans)` to `core.New(plans, ping.New())` in `RunAtlas`. This registers the module at startup.
3. Send `/ping` in the owner chat. Check the reply, then run `go test ./...` and `go vet ./...`.

```go
package ping

import (
	"context"

	"github.com/qrave1/atlas/internal/core"
	"github.com/qrave1/atlas/internal/model"
)

type Service struct{}

func New() *Service { return &Service{} }

func (s *Service) Register(r *core.Registry) {
	r.Register("/ping", s.ping)
}

func (s *Service) ping(_ context.Context, _ string) (model.Reply, error) {
	return model.Reply{Text: "На связи"}, nil
}
```

## Commands and buttons

- Commands match the full message text. Register a unique slash command such as `/ping`. The current dispatcher passes an empty handler argument for commands. A message such as `/ping hello` needs separate argument routing.
- For buttons, register a module-specific callback prefix such as `r.Register("notes", s.action)`. Return a `model.Button` with `Data: "notes:open:42"` in `model.Reply.Buttons`. Telegram looks up `notes` and passes `open:42` to the handler. Parse it with `strings.Cut(data, ":")` and validate the action and record ID before use.
- Check both the registry and the built-in routes in `internal/service/bot.go` when choosing names. Duplicate registrations panic at startup. Built-in commands and callbacks take precedence over registry handlers.
- Keep business rules in the module and propagate the handler context to storage and external clients. For AI-proposed task changes, use the planner's stored proposal and confirmation flow.

Registration exposes commands and buttons. Free text, transcribed voice and scheduled delivery currently call the planner directly. If a tool needs these entry points, plan that integration explicitly. See `internal/core/registry.go` for the contract and `internal/tools/planner/module.go` for a module with multiple routes.
