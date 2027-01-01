// Package files looks at and changes files in a running container, for the
// dashboard's Files tab. It runs short sh scripts in the container, through
// the same path as a terminal session, so it needs only what nearly every
// image has: sh, stat, head and the like, from GNU or BusyBox. See
// docs/adr/0069-file-browser.md.
//
// Paths and names are arguments of the scripts, never part of them.
package files

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	// MaxText is the largest file shown as text and edited.
	MaxText = 1 << 20
	// MaxUpload is the largest file that can be uploaded.
	MaxUpload = 256 << 20
	// MaxEntries is the most a folder lists.
	MaxEntries = 2000
	maxListing = 5 << 20
	maxPath    = 4096
)

// Run runs a command in the container: in is its input, and its output,
// errors included, goes to out. It returns once the command has ended, with
// its exit code.
type Run func(ctx context.Context, command []string, in io.Reader, out io.Writer) (int, error)

// Error is a refusal a person can do something about.
type Error struct {
	// Code is one of the codes below.
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Message }

// Codes of errors.
const (
	CodeInvalid = "invalid"
	CodeMissing = "missing"
	CodeDenied  = "denied"
	CodeExists  = "exists"
	CodeChanged = "changed"
	CodeFailed  = "failed"
)

func invalid(format string, args ...any) error {
	return &Error{Code: CodeInvalid, Message: fmt.Sprintf(format, args...)}
}

// Kinds of entries.
const (
	KindFile   = "file"
	KindFolder = "folder"
	// KindOther is a socket, a pipe or a device.
	KindOther = "other"
)

// Entry is a file or folder.
type Entry struct {
	Name string `json:"name"`
	// Kind is what it is, or what a link leads to.
	Kind string `json:"kind"`
	// Link says it is a symbolic link.
	Link bool `json:"link,omitempty"`
	// Size is a file's, in bytes.
	Size     int64     `json:"size"`
	Modified time.Time `json:"modified,omitzero"`
	// Mode is written as ls writes it: rw-r--r--.
	Mode  string `json:"mode,omitempty"`
	Owner string `json:"owner,omitempty"`
}

// Listing is what a folder holds: folders first, then by name.
type Listing struct {
	// Path is where the folder really is, links followed.
	Path    string  `json:"path"`
	Entries []Entry `json:"entries"`
	// Total is how many there are, when that is more than are listed.
	Total int `json:"total,omitempty"`
}

// Content is a file as shown and edited.
type Content struct {
	Path     string    `json:"path"`
	Size     int64     `json:"size"`
	Modified time.Time `json:"modified"`
	Mode     string    `json:"mode"`
	// Text is the content, unless Binary or TooLarge.
	Text     string `json:"text"`
	Binary   bool   `json:"binary,omitempty"`
	TooLarge bool   `json:"too_large,omitempty"`
	// Writable says the app's user may change it.
	Writable bool `json:"writable"`
	// Version changes when the file does; Write takes it back.
	Version string `json:"version"`
}

// Clean checks a path and returns it in its shortest form.
func Clean(p string) (string, error) {
	switch {
	case !strings.HasPrefix(p, "/"):
		return "", invalid("a path starts with /")
	case len(p) > maxPath:
		return "", invalid("the path is too long")
	case strings.ContainsRune(p, 0) || !utf8.ValidString(p):
		return "", invalid("the path has characters DokForge cannot use")
	}
	return path.Clean(p), nil
}

// Under reports whether p is dir or inside it. Both are clean.
func Under(p, dir string) bool {
	return p == dir || dir == "/" || strings.HasPrefix(p, dir+"/")
}

// The scripts print "ok" and a newline first, and then what was asked for,
// or "error", a code and a message.
const prelude = `LC_ALL=C; export LC_ALL
fail() { printf 'error %s\n%s' "$1" "$2"; exit 0; }
there() { [ -e "$1" ] || [ -L "$1" ]; }
`

func script(body string, args ...string) []string {
	return append([]string{"/bin/sh", "-c", prelude + body, "dokforge-files"}, args...)
}

// result splits what a script printed.
func result(out []byte) ([]byte, error) {
	line, rest, _ := bytes.Cut(out, []byte("\n"))
	if string(line) == "ok" {
		return rest, nil
	}
	if code, ok := strings.CutPrefix(string(line), "error "); ok {
		msg := strings.TrimSpace(strings.ToValidUTF8(string(rest), "�"))
		if len(msg) > 1000 {
			msg = strings.ToValidUTF8(msg[:1000], "") + "…"
		}
		return nil, &Error{Code: code, Message: msg}
	}
	msg := strings.TrimSpace(strings.ToValidUTF8(string(out), "�"))
	if len(msg) > 300 {
		msg = strings.ToValidUTF8(msg[:300], "") + "…"
	}
	if msg == "" {
		msg = "it ended without a word"
	}
	// Docker may say so in the command's output instead of refusing to
	// start it.
	if e := (*Error)(nil); errors.As(noShell(errors.New(msg)), &e) {
		return nil, e
	}
	return nil, &Error{Code: CodeFailed, Message: "the container did not run the command: " + msg}
}

// limited keeps the first max bytes and fails after them.
type limited struct {
	bytes.Buffer
	max int
}

var errTooLong = errors.New("too long")

func (l *limited) Write(p []byte) (int, error) {
	if l.Len()+len(p) > l.max {
		return 0, errTooLong
	}
	return l.Buffer.Write(p)
}

func do(ctx context.Context, run Run, in io.Reader, limit int, cmd []string) ([]byte, error) {
	out := &limited{max: limit}
	if in == nil {
		in = strings.NewReader("")
	}
	if _, err := run(ctx, cmd, in, out); err != nil {
		return nil, noShell(err)
	}
	return result(out.Bytes())
}

// noShell says what to do about an image without a shell.
func noShell(err error) error {
	if m := err.Error(); strings.Contains(m, "/bin/sh") && (strings.Contains(m, "no such file") || strings.Contains(m, "not found")) {
		return &Error{Code: CodeFailed, Message: "this app's image has no shell, so DokForge cannot look at its files"}
	}
	return err
}

const listScript = `
if [ -n "$1" ]; then d=$1; else d=$(pwd); fi
cd -P "$d" 2>/dev/null || {
	there "$d" || fail missing "$d does not exist"
	[ -d "$d" ] || fail invalid "$d is not a folder"
	fail denied "the app's user may not open $d"
}
[ -r . ] || fail denied "the app's user may not look into $d"
command -v stat >/dev/null 2>&1 && command -v xargs >/dev/null 2>&1 || fail failed "this app's image does not have the programs stat and xargs, which DokForge lists files with"
printf 'ok\n%s\0' "$(pwd -P)"
set -- * .[!.]* ..?*
printf '%s\0' "$@"
printf '\0'
printf '%s\0' "$@" | xargs -0 stat -c '%f %s %Y %u %U %n' -- 2>/dev/null
printf '\0'
printf '%s\0' "$@" | xargs -0 stat -L -c '%f %s %n' -- 2>/dev/null
printf '\0'
`

// List returns what a folder holds; with no path, the one the app starts in.
func List(ctx context.Context, run Run, dir string) (Listing, error) {
	if dir != "" {
		var err error
		if dir, err = Clean(dir); err != nil {
			return Listing{}, err
		}
	}
	out, err := do(ctx, run, nil, maxListing, script(listScript, dir))
	if errors.Is(err, errTooLong) {
		return Listing{}, &Error{Code: CodeFailed, Message: "the folder holds too many files to list"}
	}
	if err != nil {
		return Listing{}, err
	}
	return parseListing(string(out))
}

func parseListing(out string) (Listing, error) {
	cutOff := &Error{Code: CodeFailed, Message: "the list of files was cut off; try again"}
	dir, rest, ok := strings.Cut(out, "\x00")
	if !ok {
		return Listing{}, cutOff
	}
	var names []string
	for {
		var name string
		if name, rest, ok = strings.Cut(rest, "\x00"); !ok {
			return Listing{}, cutOff
		}
		if name == "" {
			break
		}
		names = append(names, name)
	}
	own, rest, ok1 := strings.Cut(rest, "\x00")
	led, _, ok2 := strings.Cut(rest, "\x00")
	if !ok1 || !ok2 {
		return Listing{}, cutOff
	}
	// A line is told by the name it ends with, so that a name with a line
	// break in it cannot pass for another file.
	take := func(lines *string, name string, fields int) []string {
		parts := strings.SplitN(*lines, " ", fields+1)
		if len(parts) != fields+1 {
			return nil
		}
		after, ok := strings.CutPrefix(parts[fields], name+"\n")
		if !ok {
			return nil
		}
		*lines = after
		return parts[:fields]
	}
	l := Listing{Path: dir, Entries: []Entry{}}
	for _, name := range names {
		f := take(&own, name, 5)
		if f == nil {
			// A pattern that matched nothing, or a file that has just gone.
			continue
		}
		mode, err := strconv.ParseUint(f[0], 16, 32)
		if err != nil {
			return Listing{}, cutOff
		}
		size, _ := strconv.ParseInt(f[1], 10, 64)
		changed, _ := strconv.ParseInt(f[2], 10, 64)
		e := Entry{Name: strings.ToValidUTF8(name, "�"), Kind: kind(mode), Size: size, Modified: time.Unix(changed, 0).UTC(), Mode: modeText(mode), Owner: f[4]}
		if e.Owner == "UNKNOWN" || e.Owner == "" {
			e.Owner = f[3]
		}
		to := take(&led, name, 2)
		if mode&0o170000 == 0o120000 {
			e.Link, e.Kind = true, KindOther
			if to != nil {
				m, _ := strconv.ParseUint(to[0], 16, 32)
				e.Kind = kind(m)
				e.Size, _ = strconv.ParseInt(to[1], 10, 64)
			}
		}
		if e.Kind != KindFile {
			e.Size = 0
		}
		l.Entries = append(l.Entries, e)
	}
	slices.SortStableFunc(l.Entries, func(a, b Entry) int {
		if (a.Kind == KindFolder) != (b.Kind == KindFolder) {
			if a.Kind == KindFolder {
				return -1
			}
			return 1
		}
		if c := strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
	if len(l.Entries) > MaxEntries {
		l.Total = len(l.Entries)
		l.Entries = l.Entries[:MaxEntries]
	}
	return l, nil
}

func kind(mode uint64) string {
	switch mode & 0o170000 {
	case 0o040000:
		return KindFolder
	case 0o100000:
		return KindFile
	}
	return KindOther
}

func modeText(mode uint64) string {
	out := []byte("rwxrwxrwx")
	for i := range out {
		if mode&(1<<(8-i)) == 0 {
			out[i] = '-'
		}
	}
	return string(out)
}

// openFile checks that $1 is a file the app's user may read.
const openFile = `
there "$1" || fail missing "$1 does not exist, or the app's user may not see it"
[ -e "$1" ] || fail missing "$1 is a link to something that does not exist"
`

const readScript = openFile + `
[ -d "$1" ] && fail invalid "$1 is a folder"
[ -f "$1" ] || fail invalid "$1 is not a file that can be shown"
[ -r "$1" ] || fail denied "the app's user may not read $1"
s=$(stat -L -c '%f %s %Y' -- "$1") || fail failed "could not look at $1"
w=no; [ -w "$1" ] && w=yes
printf 'ok\n%s %s\n' "$s" "$w"
head -c "$2" -- "$1" 2>/dev/null
`

// Read returns a file's text, with what Write needs to change it.
func Read(ctx context.Context, run Run, p string) (Content, error) {
	p, err := Clean(p)
	if err != nil {
		return Content{}, err
	}
	out, err := do(ctx, run, nil, MaxText+64<<10, script(readScript, p, strconv.Itoa(MaxText+1)))
	if err != nil {
		return Content{}, err
	}
	head, body, _ := bytes.Cut(out, []byte("\n"))
	f := strings.Fields(string(head))
	if len(f) != 4 {
		return Content{}, &Error{Code: CodeFailed, Message: "the file could not be read; try again"}
	}
	mode, _ := strconv.ParseUint(f[0], 16, 32)
	size, _ := strconv.ParseInt(f[1], 10, 64)
	changed, _ := strconv.ParseInt(f[2], 10, 64)
	c := Content{Path: p, Size: size, Modified: time.Unix(changed, 0).UTC(), Mode: modeText(mode), Writable: f[3] == "yes", Version: f[1] + " " + f[2]}
	switch {
	case len(body) > MaxText:
		c.TooLarge = true
	case bytes.IndexByte(body, 0) >= 0 || !utf8.Valid(body):
		c.Binary = true
	default:
		c.Text = string(body)
	}
	return c, nil
}

// Whatever is still coming is read before a refusal ends the script, since
// a server drops the answer of a command that left input unread. Write
// stops sending as soon as there is an answer.
const writeScript = `
fail() { printf 'error %s\n%s' "$1" "$2"; cat >/dev/null 2>&1; exit 0; }
f=$1 size=$2 want=$3
if [ "$want" = new ]; then
	there "$f" && fail exists "$f already exists"
	d=${f%/*}; [ -n "$d" ] || d=/
	[ -d "$d" ] || fail missing "$d does not exist"
	[ -w "$d" ] || fail denied "the app's user may not write in $d"
else
	[ -e "$f" ] || fail missing "$f does not exist anymore"
	[ -f "$f" ] || fail invalid "$f is not a file"
	[ -w "$f" ] || fail denied "the app's user may not change $f"
	[ "$want" = any ] || [ "$(stat -L -c '%s %Y' -- "$f")" = "$want" ] || fail changed "$f was changed since you opened it"
fi
d=${f%/*}
t=$(mktemp "$d/.dokforge-XXXXXX" 2>/dev/null) || t=$(mktemp 2>/dev/null) || fail denied "there is no place the app's user may write to"
trap 'rm -f "$t"' EXIT
trap 'exit 1' HUP INT TERM
e=$( { cat > "$t"; } 2>&1 ) || fail failed "the file did not arrive whole, and nothing was changed: $e"
n=$(wc -c < "$t")
[ "$((n))" -eq "$size" ] || fail failed "the file did not arrive whole, and nothing was changed"
trap '' HUP INT TERM
e=$( { cat "$t" > "$f"; } 2>&1 ) || {
	if [ "$want" = new ]; then rm -f "$f"; fail failed "could not write $f: $e"; fi
	trap - EXIT
	fail failed "could not write all of $f: $e. What you saved is in $t"
}
printf 'ok\n%s\n' "$(stat -L -c '%s %Y' -- "$f")"
`

// What Write expects to find.
const (
	// NewFile: nothing yet.
	NewFile = "new"
	// AnyVersion: a file, whatever is in it.
	AnyVersion = "any"
)

// Write puts size bytes of in into a file, which keeps its owner and mode.
// Version is NewFile, AnyVersion or the Version Read gave. Nothing is
// changed until everything has arrived. It returns the new version.
func Write(ctx context.Context, run Run, p, version string, size int64, in io.Reader) (string, error) {
	p, err := Clean(p)
	if err != nil {
		return "", err
	}
	if p == "/" {
		return "", invalid("give the file a name")
	}
	if size < 0 || size > MaxUpload {
		return "", invalid("a file can be up to %d MiB", MaxUpload>>20)
	}
	if version == "" {
		return "", invalid("say which version of the file this replaces")
	}
	u := &upload{in: in, out: limited{max: 64 << 10}}
	if _, err := run(ctx, script(writeScript, p, strconv.FormatInt(size, 10), version), u, writerFunc(u.answer)); err != nil {
		return "", noShell(err)
	}
	out, err := result(u.out.Bytes())
	return strings.TrimSpace(string(out)), err
}

// upload is input that ends once the script has said something: it says ok
// only after it has read everything, so before that it is a refusal.
type upload struct {
	in  io.Reader
	mu  sync.Mutex
	out limited
}

func (u *upload) Read(p []byte) (int, error) {
	u.mu.Lock()
	answered := u.out.Len() > 0
	u.mu.Unlock()
	if answered {
		return 0, io.EOF
	}
	return u.in.Read(p)
}

func (u *upload) answer(p []byte) (int, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.out.Write(p)
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

const folderScript = `
there "$1" && fail exists "$1 already exists"
e=$(mkdir -- "$1" 2>&1) || fail failed "could not make the folder: $e"
printf 'ok\n'
`

// MakeFolder makes a folder.
func MakeFolder(ctx context.Context, run Run, p string) error {
	p, err := Clean(p)
	if err != nil {
		return err
	}
	_, err = do(ctx, run, nil, 64<<10, script(folderScript, p))
	return err
}

// guard refuses to touch a folder that holds one of the arguments after the
// first, wherever a link in the path leads.
const guard = `
guard() {
	d=${1%/*}; [ -n "$d" ] || d=/
	d=$(cd -P "$d" 2>/dev/null && pwd -P) || fail missing "$1 does not exist"
	p=${d%/}/${1##*/}; shift
	case "$p" in
	/*/*) ;;
	*) [ -d "$p" ] && [ ! -L "$p" ] && fail invalid "$p is one of the container's main folders, so it stays where it is";;
	esac
	for v do
		r=$(cd -P "$v" 2>/dev/null && pwd -P) || r=$v
		case "$r/" in "$p"/*) fail invalid "$p holds the volume at $v, so it stays where it is";; esac
	done
}
`

const moveScript = guard + `
from=$1 to=$2; shift 2
there "$from" || fail missing "$from does not exist anymore"
there "$to" && fail exists "$to already exists"
guard "$from" "$@"
e=$(mv -- "$from" "$to" 2>&1) || fail failed "could not rename it: $e"
printf 'ok\n'
`

// Move renames a file or folder, or puts it somewhere else. The volumes'
// paths and what holds them cannot be moved.
func Move(ctx context.Context, run Run, from, to string, volumes []string) error {
	from, err := Clean(from)
	if err != nil {
		return err
	}
	if to, err = Clean(to); err != nil {
		return err
	}
	if from == "/" || Under(to, from) {
		return invalid("%s cannot go there", from)
	}
	_, err = do(ctx, run, nil, 64<<10, script(moveScript, append([]string{from, to}, volumes...)...))
	return err
}

const deleteScript = guard + `
there "$1" || fail missing "$1 does not exist anymore"
guard "$@"
e=$(rm -rf -- "$1" 2>&1)
there "$1" && fail failed "could not delete all of it: $e"
printf 'ok\n'
`

// Delete deletes a file, or a folder with all it holds. The volumes' paths
// and what holds them cannot be deleted.
func Delete(ctx context.Context, run Run, p string, volumes []string) error {
	p, err := Clean(p)
	if err != nil {
		return err
	}
	if p == "/" {
		return invalid("/ is everything")
	}
	_, err = do(ctx, run, nil, 64<<10, script(deleteScript, append([]string{p}, volumes...)...))
	return err
}

const downloadScript = openFile + `
if [ -d "$1" ]; then
	command -v tar >/dev/null 2>&1 || fail failed "this app's image does not have tar, which DokForge packs folders with"
	cd -P "$1" 2>/dev/null && [ -r . ] || fail denied "the app's user may not open $1"
	d=$(pwd -P)
	printf 'ok\nfolder 0\n'
	if [ "$d" = / ]; then tar -czf - . 2>/dev/null; else tar -czf - -C "${d%/*}/" "./${d##*/}" 2>/dev/null; fi
	exit
fi
[ -f "$1" ] || fail invalid "$1 is not a file that can be downloaded"
[ -r "$1" ] || fail denied "the app's user may not read $1"
s=$(stat -L -c '%s' -- "$1") || fail failed "could not look at $1"
printf 'ok\nfile %s\n' "$s"
if [ "$s" -gt 0 ]; then head -c "$s" -- "$1" 2>/dev/null; else cat -- "$1" 2>/dev/null; fi
`

// Download is what Fetch is about to send.
type Download struct {
	// Folder says it is a folder, sent as a gzipped tar archive.
	Folder bool
	// Size is a file's, or 0 when it is not known.
	Size int64
}

// Fetch sends a file, or a folder as an archive. It calls start once it
// knows there is something to send, and writes to what that returns. An
// error after that means what was sent is not whole.
func Fetch(ctx context.Context, run Run, p string, start func(Download) io.Writer) error {
	p, err := Clean(p)
	if err != nil {
		return err
	}
	f := &fetch{start: start}
	code, err := run(ctx, script(downloadScript, p), strings.NewReader(""), f)
	switch {
	case err != nil:
		return noShell(err)
	case f.to == nil:
		_, err := result(f.head.Bytes())
		if err == nil {
			err = &Error{Code: CodeFailed, Message: "the download did not start; try again"}
		}
		return err
	// GNU tar ends with 1 when a file changed while it was read.
	case code != 0 && !(f.d.Folder && code == 1):
		return &Error{Code: CodeFailed, Message: "the download was cut off"}
	case f.d.Size > 0 && f.sent != f.d.Size:
		return &Error{Code: CodeFailed, Message: "the file changed while it was read"}
	}
	return nil
}

// fetch reads the two lines before the content.
type fetch struct {
	start func(Download) io.Writer
	head  bytes.Buffer
	d     Download
	to    io.Writer
	sent  int64
}

func (f *fetch) Write(p []byte) (int, error) {
	if f.to != nil {
		n, err := f.to.Write(p)
		f.sent += int64(n)
		return n, err
	}
	f.head.Write(p)
	rest, ok := bytes.CutPrefix(f.head.Bytes(), []byte("ok\n"))
	var line, body []byte
	if ok {
		line, body, ok = bytes.Cut(rest, []byte("\n"))
	}
	if !ok {
		if f.head.Len() > 64<<10 {
			return 0, errTooLong
		}
		return len(p), nil
	}
	what, size, _ := strings.Cut(string(line), " ")
	f.d.Folder = what == "folder"
	f.d.Size, _ = strconv.ParseInt(size, 10, 64)
	f.to = f.start(f.d)
	if len(body) > 0 {
		n, err := f.to.Write(body)
		f.sent += int64(n)
		if err != nil {
			return 0, err
		}
	}
	return len(p), nil
}
