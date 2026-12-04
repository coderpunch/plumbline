package lifecycle

import (
	"github.com/coderpunch/plumbline/internal/dispatch"
	"github.com/coderpunch/plumbline/internal/platform"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/scheduler"
)

// The production types of the wiring satisfy the dependencies of Options.
var (
	_ Queue            = (*queue.PG)(nil)
	_ Facts            = (*queue.PG)(nil)
	_ AfterJob         = (*scheduler.Scheduler)(nil)
	_ Waker            = (*dispatch.Dispatcher)(nil)
	_ BotSource        = platform.Discoverer(nil)
	_ LogSource        = PodLogs{}
	_ dispatch.Starter = (*Controller)(nil)
)
