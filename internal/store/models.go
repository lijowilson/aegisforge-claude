// Package store is the only database access layer in AegisForge. Everything
// is scoped to a run/task and every state transition is written through here.
package store

import (
	"errors"
	"time"

	"github.com/google/uuid"
)

// Task statuses.
const (
	TaskQueued    = "queued"
	TaskRunning   = "running"
	TaskPROpened  = "pr_opened"
	TaskFailed    = "failed"
	TaskCancelled = "cancelled"
	TaskRejected  = "rejected"
)

// Run statuses.
const (
	RunQueued    = "queued"
	RunRunning   = "running"
	RunSucceeded = "succeeded"
	RunFailed    = "failed"
	RunCancelled = "cancelled"
)

// Artifact kinds.
const (
	ArtifactPlan            = "plan"
	ArtifactDeveloperResult = "developer_result"
	ArtifactQAReport        = "qa_report"
	ArtifactPolicyReport    = "policy_report"
	ArtifactPR              = "pr"
)

// ErrBudgetExhausted is returned when a run or the deployment has no budget
// left for another model call.
var ErrBudgetExhausted = errors.New("budget exhausted")

// ErrNotFound is returned when a row does not exist.
var ErrNotFound = errors.New("not found")

// Repo is an allowlisted GitHub repository.
type Repo struct {
	ID            int64
	FullName      string
	Enabled       bool
	TriggerLabel  string
	DefaultBranch string
	Manifest      []byte
	ManifestSHA   *string
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// Task is one unit of accepted work: a GitHub issue at a pinned base commit.
type Task struct {
	ID           uuid.UUID
	RepoID       int64
	RepoFullName string
	IssueNumber  int
	IssueTitle   string
	IssueBody    string
	IssueURL     string
	RequestedBy  string
	Source       string
	BaseRef      string
	BaseSHA      string
	Status       string
	StatusReason string
	PRNumber     *int
	PRURL        *string
	HeadSHA      *string
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// Run is one execution of a task's workflow.
type Run struct {
	ID               uuid.UUID
	TaskID           uuid.UUID
	Attempt          int
	Status           string
	Step             string
	BaseSHA          string
	Manifest         []byte
	SandboxID        *string
	BranchName       *string
	BudgetUSD        float64
	SpentUSD         float64
	MaxModelCalls    int
	ModelCalls       int
	PromptTokens     int64
	CompletionTokens int64
	QAIterations     int
	ErrorCode        *string
	ErrorMessage     *string
	StartedAt        *time.Time
	FinishedAt       *time.Time
	CreatedAt        time.Time
}

// Artifact is a durable checkpoint of an agent's structured output.
type Artifact struct {
	ID        int64
	RunID     uuid.UUID
	TaskID    uuid.UUID
	Kind      string
	Iteration int
	Content   []byte
	CreatedAt time.Time
}

// AuditEvent is one append-only audit record.
type AuditEvent struct {
	ID        int64     `json:"id"`
	RunID     *string   `json:"run_id,omitempty"`
	TaskID    *string   `json:"task_id,omitempty"`
	Actor     string    `json:"actor"`
	Action    string    `json:"action"`
	Payload   []byte    `json:"payload"`
	CreatedAt time.Time `json:"created_at"`
}

// ModelCallRecord is the accounting row for one model completion.
type ModelCallRecord struct {
	RunID            uuid.UUID
	Role             string
	Provider         string
	Model            string
	RequestID        string
	PromptTokens     int64
	CompletionTokens int64
	CostUSD          float64
	DurationMS       int
	FinishReason     string
}

// ToolInvocationRecord is the accounting row for one agent tool call.
type ToolInvocationRecord struct {
	RunID       uuid.UUID
	Role        string
	Tool        string
	Arguments   []byte
	OK          bool
	ErrorCode   string
	ExitCode    *int
	DurationMS  int
	OutputBytes int
}
