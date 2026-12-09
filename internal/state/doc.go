// Package state owns the control plane's Postgres schema and queries: projects,
// services, nodes, deploys and the desired-state documents sent to agents.
// Migrations are reversible so a failed upgrade can roll itself back.
package state
