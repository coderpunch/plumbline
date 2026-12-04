package model

// TaskAction is the column task.action: the EE Task.action (Spec 4.10.2,
// Spec 3.2.7, OA:L2770-L2831).
type TaskAction string

const (
	TaskAppSync          TaskAction = "app-sync"
	TaskScheduleFire     TaskAction = "schedule-fire"
	TaskPurge            TaskAction = "purge"
	TaskWebhookReconcile TaskAction = "webhook-reconcile" // M7
	TaskRollupRepair     TaskAction = "rollup-repair"
	TaskRetention        TaskAction = "retention"
	TaskLogExpire        TaskAction = "log-expire"
	TaskSessionExpire    TaskAction = "session-expire"
	TaskIngest           TaskAction = "ingest"
	TaskRemediateScan    TaskAction = "remediate-scan"
	TaskPackageFanout    TaskAction = "package-fanout"
	TaskDepotKVPurge     TaskAction = "depot-kv-purge"
)

// TaskActions lists the actions in the order of the table of Spec 4.10.2.
var TaskActions = []TaskAction{
	TaskAppSync, TaskScheduleFire, TaskPurge, TaskWebhookReconcile, TaskRollupRepair, TaskRetention,
	TaskLogExpire, TaskSessionExpire, TaskIngest, TaskRemediateScan, TaskPackageFanout, TaskDepotKVPurge,
}

// taskActionInfo holds the executor and the initial priority of each action (Spec 4.10.2).
var taskActionInfo = map[TaskAction]struct {
	executor TaskExecutor
	priority int
}{
	TaskAppSync:          {ExecutorController, 80},
	TaskScheduleFire:     {ExecutorController, 0},
	TaskPurge:            {ExecutorAPI, 60},
	TaskWebhookReconcile: {ExecutorController, 30},
	TaskRollupRepair:     {ExecutorController, 20},
	TaskRetention:        {ExecutorController, 10},
	TaskLogExpire:        {ExecutorAPI, 10},
	TaskSessionExpire:    {ExecutorAPI, 10},
	TaskIngest:           {ExecutorAPI, 90},
	TaskRemediateScan:    {ExecutorAPI, 50},
	TaskPackageFanout:    {ExecutorAPI, 40},
	TaskDepotKVPurge:     {ExecutorController, 70},
}

// Valid reports whether a is one of the actions of Spec 4.10.2. The column
// CHECK only asks for the pattern ^[a-z][a-z-]{1,39}$ (Spec 3.2.7).
func (a TaskAction) Valid() bool { _, ok := taskActionInfo[a]; return ok }

// Executor is the role that runs the action (Spec 4.10.2), or "" for an unknown action.
func (a TaskAction) Executor() TaskExecutor { return taskActionInfo[a].executor }

// Priority is the initial priority of the action (Spec 4.10.2), or 0 for an unknown action.
func (a TaskAction) Priority() int { return taskActionInfo[a].priority }

// TaskType is the column task.type: the EE Task.type (Spec 4.10.1). It is
// external if the task names one organization, else internal.
type TaskType string

const (
	TaskInternal TaskType = "internal"
	TaskExternal TaskType = "external"
)

// TaskTypes lists the values of the CHECK list of task.type.
var TaskTypes = []TaskType{TaskInternal, TaskExternal}

// Valid reports whether t is a value of the CHECK list of task.type.
func (t TaskType) Valid() bool { return contains(TaskTypes, t) }

// TaskExecutor is the column task.executor: the role that runs the task (ADR-004).
type TaskExecutor string

const (
	ExecutorAPI        TaskExecutor = "api"
	ExecutorController TaskExecutor = "controller"
)

// TaskExecutors lists the values of the CHECK list of task.executor.
var TaskExecutors = []TaskExecutor{ExecutorAPI, ExecutorController}

// Valid reports whether e is a value of the CHECK list of task.executor.
func (e TaskExecutor) Valid() bool { return contains(TaskExecutors, e) }

// TaskState is the column task.state (Spec 3.2.7).
type TaskState string

const (
	TaskPending TaskState = "pending"
	TaskRunning TaskState = "running"
)

// TaskStates lists the values of the CHECK list of task.state.
var TaskStates = []TaskState{TaskPending, TaskRunning}

// Valid reports whether s is a value of the CHECK list of task.state.
func (s TaskState) Valid() bool { return contains(TaskStates, s) }

// TaskResult is the column task_history.result (Spec 3.2.7, Spec 3.3.10).
type TaskResult string

const (
	TaskSuccess   TaskResult = "success"
	TaskFailed    TaskResult = "failed"
	TaskCancelled TaskResult = "cancelled"
)

// TaskResults lists the values of the CHECK list of task_history.result.
var TaskResults = []TaskResult{TaskSuccess, TaskFailed, TaskCancelled}

// Valid reports whether r is a value of the CHECK list of task_history.result.
func (r TaskResult) Valid() bool { return contains(TaskResults, r) }

// Task reasons: the trigger of a task (Spec 4.10.1). A schedule-fire task has
// the scheduler name as its reason instead (Spec 3.4.4).
const (
	TaskReasonCron       = "cron"
	TaskReasonStartup    = "startup"
	TaskReasonAPIRequest = "api-request"
	TaskReasonWebhook    = "webhook"
	TaskReasonParentTask = "parent-task"
)
