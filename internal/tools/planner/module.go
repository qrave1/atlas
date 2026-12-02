package planner

import (
	"context"
	"github.com/qrave1/atlas/internal/core"
	"github.com/qrave1/atlas/internal/model"
	"strings"
)

func (s *Service) Register(r *core.Registry) {
	for name, cmd := range map[string]func(context.Context) (model.Reply, error){"/tasks": s.Tasks, "/today": s.Today, "today": s.Today, "/epics": s.Epics} {
		r.Register(name, func(ctx context.Context, _ string) (model.Reply, error) { return cmd(ctx) })
	}
	for name, h := range map[string]func(context.Context, string, string) (model.Reply, error){"daily": s.DailyAction, "epic": s.EpicAction, "remind": s.Reminder} {
		r.Register(name, func(ctx context.Context, data string) (model.Reply, error) {
			action, id, _ := strings.Cut(data, ":")
			return h(ctx, action, id)
		})
	}
}
