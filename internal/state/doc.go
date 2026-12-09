// Package state owns the control plane's stored state: nodes, join tokens and
// desired-state generations for now, and projects, services and deploys later.
// FileStore keeps it in a JSON file until the Postgres store, with reversible
// migrations, replaces it.
package state
