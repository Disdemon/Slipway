package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/Disdemon/Slipway/internal/dbdata"
)

// What is in a service's database, for the dashboard's Data tab. Each
// request is a short terminal session in the database's container, without
// a terminal. See docs/adr/0061-database-data.md.

const (
	// dataWait is how long a request may take in all: the database's own
	// limit, and time to start its client and carry the answer.
	dataWait = dbdata.Timeout + 15*time.Second
	// maxDataOutput is the most a client's answer may be.
	maxDataOutput = 6 << 20
)

// dataOf returns the engine of a service's database and how to run its
// client.
func (cp *ControlPlane) dataOf(ctx context.Context, project, env, name string) (string, dbdata.Run, error) {
	svc, err := cp.store.GetService(ctx, project, env, name)
	if err != nil {
		return "", nil, err
	}
	if svc.Database == nil {
		return "", nil, &invalidArgError{fmt.Errorf("%s is not a database Slipway runs", name)}
	}
	return svc.Database.Engine, func(ctx context.Context, command []string, input string) (string, error) {
		return cp.runIn(ctx, project, env, name, command, input)
	}, nil
}

// runIn runs a command in a service's container and returns its output.
func (cp *ControlPlane) runIn(ctx context.Context, project, env, name string, command []string, input string) (string, error) {
	sh, err := cp.OpenShell(ctx, project, env, name, ShellOptions{Command: command})
	if err != nil {
		return "", err
	}
	defer sh.Close()
	type answer struct {
		out string
		err error
	}
	done := make(chan answer, 1)
	go func() {
		var out strings.Builder
		for {
			p, end, err := sh.Recv()
			switch {
			case err != nil:
				done <- answer{err: unavailableError{"the connection to the database's server was lost"}}
				return
			case end != nil && end.Error != "":
				done <- answer{err: unavailableError{end.Error}}
				return
			case end != nil:
				done <- answer{out: out.String()}
				return
			}
			if out.Len()+len(p) > maxDataOutput {
				done <- answer{err: unavailableError{"the database's answer is too long"}}
				return
			}
			out.Write(p)
		}
	}()
	// Input goes in pieces a message can carry.
	for len(input) > 0 {
		n := min(len(input), 32<<10)
		if _, err := sh.Write([]byte(input[:n])); err != nil {
			break // The command ended: its output says why.
		}
		input = input[n:]
	}
	if err := sh.CloseInput(); err != nil && !errors.Is(err, io.ErrClosedPipe) {
		cp.log.Debug("close a command's input", "err", err)
	}
	select {
	case a := <-done:
		return a.out, a.err
	case <-ctx.Done():
		return "", unavailableError{"the database took too long to answer"}
	}
}

// dataErr makes the database's own words a bad request, not a fault.
func dataErr(err error) error {
	var e *dbdata.Error
	if errors.As(err, &e) || errors.Is(err, dbdata.ErrInvalid) {
		return &invalidArgError{err}
	}
	return err
}

// DataTables lists what is in a service's database.
func (cp *ControlPlane) DataTables(ctx context.Context, project, env, name string) ([]dbdata.Table, error) {
	ctx, cancel := context.WithTimeout(ctx, dataWait)
	defer cancel()
	engine, run, err := cp.dataOf(ctx, project, env, name)
	if err != nil {
		return nil, err
	}
	out, err := dbdata.Tables(ctx, run, engine)
	return out, dataErr(err)
}

// DataRows returns a page of a table.
func (cp *ControlPlane) DataRows(ctx context.Context, project, env, name string, r dbdata.PageRequest) (dbdata.Page, error) {
	ctx, cancel := context.WithTimeout(ctx, dataWait)
	defer cancel()
	engine, run, err := cp.dataOf(ctx, project, env, name)
	if err != nil {
		return dbdata.Page{}, err
	}
	out, err := dbdata.Rows(ctx, run, engine, r)
	return out, dataErr(err)
}

// DataQuery runs SQL in a service's database. Without write, the database
// refuses to change anything.
func (cp *ControlPlane) DataQuery(ctx context.Context, project, env, name, sql string, write bool) ([]dbdata.Result, error) {
	ctx, cancel := context.WithTimeout(ctx, dataWait)
	defer cancel()
	engine, run, err := cp.dataOf(ctx, project, env, name)
	if err != nil {
		return nil, err
	}
	out, err := dbdata.Query(ctx, run, engine, sql, write)
	return out, dataErr(err)
}

// ChangeData inserts, updates or deletes one row of a service's database.
func (cp *ControlPlane) ChangeData(ctx context.Context, project, env, name string, c dbdata.Change) error {
	ctx, cancel := context.WithTimeout(ctx, dataWait)
	defer cancel()
	engine, run, err := cp.dataOf(ctx, project, env, name)
	if err != nil {
		return err
	}
	return dataErr(dbdata.ChangeRow(ctx, run, engine, c))
}
