package state

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// AI providers. Only Anthropic for now; see ADR-013.
const ProviderAnthropic = "anthropic"

// DefaultAIModel is the model diagnosis uses unless another is set.
const DefaultAIModel = "claude-opus-5-5"

// AISettings is the AI provider diagnosis uses, with the user's own key.
type AISettings struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	// APIKey is never shown.
	APIKey    string    `json:"-"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Normalized fills in defaults and checks the settings.
func (a AISettings) Normalized() (AISettings, error) {
	a.Provider = strings.TrimSpace(a.Provider)
	if a.Provider == "" {
		a.Provider = ProviderAnthropic
	}
	if a.Provider != ProviderAnthropic {
		return a, fmt.Errorf("provider %q is not supported; use %q", a.Provider, ProviderAnthropic)
	}
	a.Model = strings.TrimSpace(a.Model)
	if a.Model == "" {
		a.Model = DefaultAIModel
	}
	if len(a.Model) > 100 || strings.ContainsAny(a.Model, " \t\n/") {
		return a, fmt.Errorf("model %q is not a model id", a.Model)
	}
	a.APIKey = strings.TrimSpace(a.APIKey)
	if a.APIKey == "" {
		return a, errors.New("an API key is required")
	}
	return a, nil
}

// AISettings implements Store.
func (s *PostgresStore) AISettings(ctx context.Context) (AISettings, error) {
	var a AISettings
	err := s.pool.QueryRow(ctx, "SELECT provider, model, api_key, updated_at FROM ai_settings").
		Scan(&a.Provider, &a.Model, &a.APIKey, &a.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, kindError(ErrNotFound, errors.New("no AI provider is set"))
	}
	if err != nil {
		return a, err
	}
	a.APIKey, err = s.keys.openString(settingsScope, labelAIKey, a.APIKey)
	return a, err
}

// SaveAISettings implements Store.
func (s *PostgresStore) SaveAISettings(ctx context.Context, a AISettings, now time.Time) (AISettings, error) {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if strings.TrimSpace(a.APIKey) == "" {
			err := tx.QueryRow(ctx, "SELECT api_key FROM ai_settings").Scan(&a.APIKey)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if a.APIKey, err = s.keys.openString(settingsScope, labelAIKey, a.APIKey); err != nil {
				return err
			}
		}
		var err error
		if a, err = a.Normalized(); err != nil {
			return kindError(ErrInvalid, err)
		}
		a.UpdatedAt = now
		sealed, err := s.keys.sealString(settingsScope, labelAIKey, a.APIKey)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx,
			`INSERT INTO ai_settings (provider, model, api_key, updated_at) VALUES ($1, $2, $3, $4)
			 ON CONFLICT (singleton) DO UPDATE SET provider = EXCLUDED.provider, model = EXCLUDED.model,
			   api_key = EXCLUDED.api_key, updated_at = EXCLUDED.updated_at`,
			a.Provider, a.Model, sealed, now)
		return err
	})
	return a, err
}

// DeleteAISettings implements Store.
func (s *PostgresStore) DeleteAISettings(ctx context.Context) error {
	_, err := s.pool.Exec(ctx, "DELETE FROM ai_settings")
	return err
}

// DiagnosisSubject is what a diagnosis looks at.
type DiagnosisSubject string

const (
	SubjectDeploy  DiagnosisSubject = "deploy"
	SubjectBuild   DiagnosisSubject = "build"
	SubjectService DiagnosisSubject = "service"
)

// DiagnosisStatus is where a diagnosis stands.
type DiagnosisStatus string

const (
	DiagnosisRunning   DiagnosisStatus = "running"
	DiagnosisSucceeded DiagnosisStatus = "succeeded"
	DiagnosisFailed    DiagnosisStatus = "failed"
)

// Diagnosis is one AI diagnosis of a service.
type Diagnosis struct {
	Number        int              `json:"number"`
	Subject       DiagnosisSubject `json:"subject"`
	SubjectNumber int              `json:"subject_number,omitempty"`
	Status        DiagnosisStatus  `json:"status"`
	RequestedBy   string           `json:"requested_by,omitempty"`
	// AlertID is the alert that started it, if one did.
	AlertID int64 `json:"alert_id,omitempty"`
	// Prompt is what was sent to the model, after redaction; only
	// GetDiagnosis fills it in.
	Prompt string `json:"prompt,omitempty"`
	// Result is the diagnosis, in Markdown.
	Result string `json:"result,omitempty"`
	// Message says why a diagnosis failed.
	Message      string     `json:"message,omitempty"`
	Model        string     `json:"model,omitempty"`
	InputTokens  int        `json:"input_tokens,omitempty"`
	OutputTokens int        `json:"output_tokens,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	FinishedAt   *time.Time `json:"finished_at,omitempty"`
}

// DiagnosisOutcome is how a diagnosis ended.
type DiagnosisOutcome struct {
	Status       DiagnosisStatus
	Prompt       string
	Result       string
	Message      string
	Model        string
	InputTokens  int
	OutputTokens int
}

// maxDiagnosisText caps, in characters, what a diagnosis keeps of its
// prompt and result.
const maxDiagnosisText = 256 << 10

// MaxRunningDiagnoses is how many diagnoses a service may have running.
const MaxRunningDiagnoses = 2

// CreateDiagnosis implements Store.
func (s *PostgresStore) CreateDiagnosis(ctx context.Context, project, env, name string, subject DiagnosisSubject, subjectNumber int, by string, now time.Time) (Diagnosis, error) {
	switch subject {
	case SubjectDeploy, SubjectBuild:
		if subjectNumber <= 0 {
			return Diagnosis{}, kindError(ErrInvalid, fmt.Errorf("a %s number is required", subject))
		}
	case SubjectService:
		subjectNumber = 0
	default:
		return Diagnosis{}, kindError(ErrInvalid, fmt.Errorf("cannot diagnose a %q", subject))
	}
	d := Diagnosis{Subject: subject, SubjectNumber: subjectNumber, Status: DiagnosisRunning, RequestedBy: by, CreatedAt: now}
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		id, err := serviceID(ctx, tx, project, env, name)
		if err != nil {
			return err
		}
		// Lock the service so two requests cannot both pass the count.
		if _, err := tx.Exec(ctx, "SELECT 1 FROM services WHERE id = $1 FOR UPDATE", id); err != nil {
			return err
		}
		var running int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM diagnoses WHERE service_id = $1 AND status = 'running'", id).
			Scan(&running); err != nil {
			return err
		}
		if running >= MaxRunningDiagnoses {
			return kindError(ErrConflict, errors.New("this service already has diagnoses running; wait for them to finish"))
		}
		return tx.QueryRow(ctx,
			`INSERT INTO diagnoses (service_id, number, subject, subject_number, status, requested_by, created_at)
			 SELECT $1, coalesce(max(number), 0) + 1, $2, $3, 'running', $4, $5 FROM diagnoses WHERE service_id = $1
			 RETURNING number`,
			id, subject, subjectNumber, by, now).Scan(&d.Number)
	})
	return d, err
}

// FinishDiagnosis implements Store.
func (s *PostgresStore) FinishDiagnosis(ctx context.Context, project, env, name string, number int, out DiagnosisOutcome, now time.Time) error {
	if out.Status != DiagnosisSucceeded && out.Status != DiagnosisFailed {
		return kindError(ErrInvalid, fmt.Errorf("a diagnosis cannot finish as %q", out.Status))
	}
	id, err := serviceID(ctx, s.pool, project, env, name)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx,
		`UPDATE diagnoses SET status = $3, prompt = $4, result = $5, message = $6, model = $7,
		   input_tokens = $8, output_tokens = $9, finished_at = $10
		 WHERE service_id = $1 AND number = $2 AND status = 'running'`,
		id, number, out.Status, clip(out.Prompt, maxDiagnosisText), clip(out.Result, maxDiagnosisText),
		clip(out.Message, 2000), out.Model, out.InputTokens, out.OutputTokens, now)
	return err
}

// FailStaleDiagnoses implements Store.
func (s *PostgresStore) FailStaleDiagnoses(ctx context.Context, before, now time.Time) (int, error) {
	tag, err := s.pool.Exec(ctx,
		`UPDATE diagnoses SET status = 'failed', message = 'slipd stopped before the diagnosis finished', finished_at = $2
		 WHERE status = 'running' AND created_at < $1`, before, now)
	return int(tag.RowsAffected()), err
}

const diagnosisColumns = `number, subject, subject_number, status, requested_by, coalesce(alert_id, 0), result, message, model,
	input_tokens, output_tokens, created_at, finished_at`

func scanDiagnosis(row pgx.Row, extra ...any) (Diagnosis, error) {
	var d Diagnosis
	dest := append([]any{&d.Number, &d.Subject, &d.SubjectNumber, &d.Status, &d.RequestedBy, &d.AlertID, &d.Result, &d.Message,
		&d.Model, &d.InputTokens, &d.OutputTokens, &d.CreatedAt, &d.FinishedAt}, extra...)
	err := row.Scan(dest...)
	return d, err
}

// ListDiagnoses implements Store.
func (s *PostgresStore) ListDiagnoses(ctx context.Context, project, env, name string, limit int) ([]Diagnosis, error) {
	id, err := serviceID(ctx, s.pool, project, env, name)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 100 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, "SELECT "+diagnosisColumns+" FROM diagnoses WHERE service_id = $1 ORDER BY number DESC LIMIT $2", id, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Diagnosis{}
	for rows.Next() {
		d, err := scanDiagnosis(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// GetDiagnosis implements Store.
func (s *PostgresStore) GetDiagnosis(ctx context.Context, project, env, name string, number int) (Diagnosis, error) {
	id, err := serviceID(ctx, s.pool, project, env, name)
	if err != nil {
		return Diagnosis{}, err
	}
	var prompt string
	d, err := scanDiagnosis(s.pool.QueryRow(ctx,
		"SELECT "+diagnosisColumns+", prompt FROM diagnoses WHERE service_id = $1 AND number = $2", id, number), &prompt)
	if errors.Is(err, pgx.ErrNoRows) {
		return d, kindError(ErrNotFound, fmt.Errorf("no diagnosis #%d", number))
	}
	d.Prompt = prompt
	return d, err
}
