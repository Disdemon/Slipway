package state

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// DeployLink is the address that deploys a service when something posts to
// it. See docs/adr/0067-deploy-links.md.
type DeployLink struct {
	ID        string
	Secret    string
	CreatedAt time.Time
	// UsedAt is when it last deployed the service.
	UsedAt *time.Time
}

// DeployLink implements Store.
func (s *PostgresStore) DeployLink(ctx context.Context, project, env, name string) (*DeployLink, error) {
	id, err := serviceID(ctx, s.pool, project, env, name)
	if err != nil {
		return nil, err
	}
	l, _, err := s.scanDeployLink(s.pool.QueryRow(ctx, deployLinkSelect+" WHERE id = $1 AND deploy_link_id IS NOT NULL", id))
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	return &l, err
}

const deployLinkSelect = "SELECT id, project_id, deploy_link_id, deploy_link_secret, deploy_link_created_at, deploy_link_used_at FROM services"

func (s *PostgresStore) scanDeployLink(row pgx.Row) (DeployLink, string, error) {
	var l DeployLink
	var service, project string
	err := row.Scan(&service, &project, &l.ID, &l.Secret, &l.CreatedAt, &l.UsedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return l, "", ErrNotFound
	}
	if err != nil {
		return l, "", err
	}
	l.Secret, err = s.keys.openString(projectScope(project), labelDeployLink, l.Secret)
	return l, service, err
}

// NewDeployLink implements Store.
func (s *PostgresStore) NewDeployLink(ctx context.Context, project, env, name string, now time.Time) (DeployLink, error) {
	l := DeployLink{ID: randomHex(8), Secret: randomHex(24), CreatedAt: now}
	svc, err := s.GetService(ctx, project, env, name)
	if err != nil {
		return l, err
	}
	if svc.Database != nil {
		return l, kindError(ErrInvalid, fmt.Errorf("%s is a database: DokForge picks its image, so there is nothing new to deploy", svc.Label()))
	}
	sealed, err := s.keys.sealString(projectScope(svc.projectID), labelDeployLink, l.Secret)
	if err != nil {
		return l, err
	}
	_, err = s.pool.Exec(ctx, `UPDATE services SET deploy_link_id = $2, deploy_link_secret = $3, deploy_link_created_at = $4, deploy_link_used_at = NULL
		WHERE id = $1`, svc.ID, l.ID, sealed, now)
	return l, err
}

// DeleteDeployLink implements Store.
func (s *PostgresStore) DeleteDeployLink(ctx context.Context, project, env, name string) error {
	id, err := serviceID(ctx, s.pool, project, env, name)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `UPDATE services SET deploy_link_id = NULL, deploy_link_secret = NULL, deploy_link_created_at = NULL, deploy_link_used_at = NULL
		WHERE id = $1`, id)
	return err
}

// ServiceByDeployLink implements Store.
func (s *PostgresStore) ServiceByDeployLink(ctx context.Context, linkID string) (Service, DeployLink, error) {
	l, id, err := s.scanDeployLink(s.pool.QueryRow(ctx, deployLinkSelect+" WHERE deploy_link_id = $1", linkID))
	if err != nil {
		return Service{}, l, err
	}
	svc, err := s.scanService(s.pool.QueryRow(ctx, serviceSelect+" WHERE s.id = $1", id))
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	return svc, l, err
}

// DeployLinkUsed implements Store.
func (s *PostgresStore) DeployLinkUsed(ctx context.Context, linkID string, now time.Time) error {
	_, err := s.pool.Exec(ctx, "UPDATE services SET deploy_link_used_at = $2 WHERE deploy_link_id = $1", linkID, now)
	return err
}
