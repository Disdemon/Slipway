package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/Disdemon/DokForge/internal/dbdata"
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
		return "", nil, &invalidArgError{fmt.Errorf("%s is not a database DokForge runs", name)}
	}
	if svc.Database.KeepsFiles() {
		return "", nil, &invalidArgError{fmt.Errorf("%s keeps files, not tables", name)}
	}
	return svc.Database.Engine, func(ctx context.Context, command []string, input string) (string, error) {
		return cp.runIn(ctx, project, env, name, command, input)
	}, nil
}

// errDataTooLong is an answer longer than maxDataOutput.
var errDataTooLong = unavailableError{"the database's answer is too long"}

// runIn runs a command in a service's container and returns its output.
func (cp *ControlPlane) runIn(ctx context.Context, project, env, name string, command []string, input string) (string, error) {
	var out strings.Builder
	_, err := cp.stream(ctx, project, env, name, command, strings.NewReader(input), writeFunc(func(p []byte) (int, error) {
		if out.Len()+len(p) > maxDataOutput {
			return 0, errDataTooLong
		}
		return out.Write(p)
	}))
	if err != nil && ctx.Err() != nil {
		err = unavailableError{"the database took too long to answer"}
	}
	return out.String(), err
}

type writeFunc func([]byte) (int, error)

func (f writeFunc) Write(p []byte) (int, error) { return f(p) }

// stream runs a command in a service's container. What in has goes to it
// as it is read, and its output to out as it comes, until the command ends;
// it returns the exit code. When reading in or writing out fails, or ctx
// ends, so does the command, with that error. Nothing goes to out once it
// has returned.
func (cp *ControlPlane) stream(ctx context.Context, project, env, name string, command []string, in io.Reader, out io.Writer) (int, error) {
	sh, err := cp.OpenShell(ctx, project, env, name, ShellOptions{Command: command})
	if err != nil {
		return 0, err
	}
	return cp.streamShell(ctx, sh, in, out)
}

// streamShell is stream for a session that is open. It closes it.
func (cp *ControlPlane) streamShell(ctx context.Context, sh ShellSession, in io.Reader, out io.Writer) (int, error) {
	defer sh.Close()
	var mu sync.Mutex
	over := false
	defer func() {
		mu.Lock()
		over = true
		mu.Unlock()
	}()
	write := func(p []byte) error {
		mu.Lock()
		defer mu.Unlock()
		if over {
			return io.ErrClosedPipe
		}
		_, err := out.Write(p)
		return err
	}
	type answer struct {
		code int
		err  error
	}
	done := make(chan answer, 1)
	go func() {
		for {
			p, end, err := sh.Recv()
			switch {
			case err != nil:
				done <- answer{err: unavailableError{"the connection to the service's server was lost"}}
				return
			case end != nil && end.Error != "":
				done <- answer{err: unavailableError{end.Error}}
				return
			case end != nil:
				done <- answer{code: end.ExitCode}
				return
			}
			if err := write(p); err != nil {
				done <- answer{err: err}
				return
			}
		}
	}()
	sent := make(chan error, 1)
	go func() {
		// Input goes in pieces a message can carry.
		buf := make([]byte, 32<<10)
		for {
			n, err := in.Read(buf)
			if n > 0 {
				if _, werr := sh.Write(buf[:n]); werr != nil {
					return // The command ended: its output says why.
				}
			}
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				sent <- err
				return
			}
		}
		if err := sh.CloseInput(); err != nil && !errors.Is(err, io.ErrClosedPipe) {
			cp.log.Debug("close a command's input", "err", err)
		}
	}()
	select {
	case a := <-done:
		return a.code, a.err
	case err := <-sent:
		return 0, err
	case <-ctx.Done():
		return 0, ctx.Err()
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

// DatabaseHealth asks a service's database how it is doing.
func (cp *ControlPlane) DatabaseHealth(ctx context.Context, project, env, name string) (dbdata.Health, error) {
	ctx, cancel := context.WithTimeout(ctx, dataWait)
	defer cancel()
	engine, run, err := cp.dataOf(ctx, project, env, name)
	if err != nil {
		return dbdata.Health{}, err
	}
	out, err := dbdata.ReadHealth(ctx, run, engine)
	return out, dataErr(err)
}

// SetQueryStats turns a database's counting of its statements on or off,
// which restarts it.
func (cp *ControlPlane) SetQueryStats(ctx context.Context, project, env, name string, on bool) (ServiceView, error) {
	svc, change, err := cp.store.SetQueryStats(ctx, project, env, name, on, cp.now())
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	cp.notify(change)
	cp.emit(EventService, project, env, name)
	cp.log.Info("counting of queries set", "service", svc.Label(), "on", svc.QueryStats)
	return cp.view(svc, cp.reports.workloads(svc.NodeID)), nil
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
