package state

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Disdemon/Slipway/internal/workload"
)

// Pre-deploy commands: see docs/adr/0048-pre-deploy-command.md.

// PreDeployStatus is how a deploy's pre-deploy command ended; "" while it
// has not, or when the deploy runs none.
type PreDeployStatus string

const (
	PreDeploySucceeded PreDeployStatus = "succeeded"
	PreDeployFailed    PreDeployStatus = "failed"
)

// PreDeployLog is what a deploy's pre-deploy command did.
type PreDeployLog struct {
	Deploy  int             `json:"deploy"`
	Command string          `json:"command,omitempty"`
	Status  PreDeployStatus `json:"status,omitempty"`
	// Output is the end of what the command printed, once it finished.
	Output string `json:"output,omitempty"`
}

// MaxPreDeployOutput is how much of a command's output is kept.
const MaxPreDeployOutput = 64 << 10

// NeedsPreDeploy reports whether the service's latest deploy waits for a
// pre-deploy command: it has one, and Slipway did not make the deploy by
// rolling back, which leaves the old version serving.
func (s Service) NeedsPreDeploy() bool {
	return s.Spec.PreDeploy != nil && !s.Deploy.Automatic && s.Deploy.PreDeploy != PreDeploySucceeded
}

// FinishPreDeploy implements Store.
func (s *PostgresStore) FinishPreDeploy(ctx context.Context, serviceID string, number int, status PreDeployStatus, output string) (bool, error) {
	if status != PreDeploySucceeded && status != PreDeployFailed {
		return false, fmt.Errorf("state: a pre-deploy command cannot finish as %q", status)
	}
	// Postgres takes no NUL in text.
	output = strings.ReplaceAll(strings.ToValidUTF8(output, "�"), "\x00", "")
	if len(output) > MaxPreDeployOutput {
		output = strings.ToValidUTF8(output[len(output)-MaxPreDeployOutput:], "")
	}
	tag, err := s.pool.Exec(ctx,
		`UPDATE deploys SET pre_deploy = $3, pre_deploy_output = $4
		 WHERE service_id = $1 AND number = $2 AND status = 'pending' AND pre_deploy = ''`,
		serviceID, number, string(status), output)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// GetPreDeployLog implements Store.
func (s *PostgresStore) GetPreDeployLog(ctx context.Context, project, env, name string, number int) (PreDeployLog, error) {
	d, err := s.GetDeploy(ctx, project, env, name, number)
	if err != nil {
		return PreDeployLog{}, err
	}
	out := PreDeployLog{Deploy: d.Number, Status: d.PreDeploy}
	if d.Spec.PreDeploy != nil {
		out.Command = d.Spec.PreDeploy.Command
	}
	id, err := serviceID(ctx, s.pool, project, env, name)
	if err != nil {
		return PreDeployLog{}, err
	}
	err = s.pool.QueryRow(ctx, "SELECT pre_deploy_output FROM deploys WHERE service_id = $1 AND number = $2", id, number).Scan(&out.Output)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, kindError(ErrNotFound, fmt.Errorf("no such deploy"))
	}
	return out, err
}

// SetPreDeploy implements Store: it sets or, with nil, removes a service's
// pre-deploy command, keeping the rest of the service, and deploys it.
func (s *PostgresStore) SetPreDeploy(ctx context.Context, project, env, name string, p *workload.PreDeploy, now time.Time) (Service, Change, error) {
	return s.changeService(ctx, project, env, name, now, deployMeta{}, func(_ Service, spec *workload.Spec, _ *serviceSettings) error {
		spec.PreDeploy = p
		return nil
	})
}
