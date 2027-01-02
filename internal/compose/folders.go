package compose

import (
	"path"
	"regexp"
	"slices"
	"strings"
)

// Folders of the server that an app keeps its files in, which Compose calls
// bind mounts. Here they are volumes. See
// docs/adr/0136-folders-become-volumes.md.

// serverFolders are the server's own, and those that hold other people's too.
var serverFolders = regexp.MustCompile(`^/(bin|boot|dev|etc|home|lib|lib64|media|mnt|opt|proc|root|run|sbin|srv|sys|tmp|usr|var)?$` +
	`|^/(bin|boot|dev|etc|lib|lib64|proc|run|sbin|sys|usr)/|^/var/(cache|lib|log|run|spool|tmp)$|^/var/(run|lib/(docker|containerd|dpkg|systemd))/`)

// insideOnly are places in a container where a volume would do harm.
var insideOnly = regexp.MustCompile(`^/$|^/(bin|boot|dev|lib|lib64|proc|run|sbin|sys)(/|$)|^/(etc|usr|var|var/run)$|^/var/run/|^/docker-entrypoint-initdb\.d(/|$)`)

// fileNames are files without an ending.
var fileNames = regexp.MustCompile(`(?i)(file|^hosts|^hostname|^passwd|^group|^shadow|^localtime|^timezone|^crontab|^license|^readme|^machine-id)$`)

func looksLikeFile(p string) bool {
	base := path.Base(p)
	return fileNames.MatchString(base) || path.Ext(base) != "" && !strings.HasSuffix(base, ".d")
}

// OwnFolder reports whether what is mounted from source on a server, at target
// in an app's container, is a folder of the app's own. A single file is not, nor
// is one of the server's folders, such as its time zone or Docker's socket. An
// ending tells a file: nobody has looked.
func OwnFolder(source, target string) bool {
	target = path.Clean(target)
	source = path.Clean(source)
	if source == "." || source == "" || !path.IsAbs(target) || insideOnly.MatchString(target) || looksLikeFile(source) || looksLikeFile(target) {
		return false
	}
	// What other platforms keep for an app.
	if strings.HasPrefix(source, "/etc/dokploy/applications/") || strings.HasPrefix(source, "/etc/dokploy/compose/") {
		return true
	}
	return !serverFolders.MatchString(source)
}

// dataWords are in the names of folders that an app writes to, and that no
// repository brings along.
var dataWords = []string{"data", "pgdata", "storage", "upload", "uploads", "media", "backup", "backups"}

// writtenTo reports whether a folder beside a Compose file in a repository is
// one that the app fills, and not part of the repository.
func writtenTo(source string) bool {
	words := strings.FieldsFunc(strings.ToLower(path.Base(source)), func(r rune) bool { return r == '-' || r == '_' || r == '.' })
	return slices.ContainsFunc(words, func(w string) bool { return slices.Contains(dataWords, w) })
}

// volumeFor is the volume that a folder of the server becomes here, or "" if it
// stays behind. With a repository, a folder beside the file is most likely in
// it, and a volume would hide what later versions bring.
func volumeFor(m Mount, src Source, taken []string) string {
	source := path.Clean(strings.TrimPrefix(m.Source, "~/"))
	beside := !path.IsAbs(source) && !strings.HasPrefix(m.Source, "~") && !strings.HasPrefix(path.Clean(path.Join(src.Dir, source)), "..")
	if m.Source == "~" || !OwnFolder(source, m.Target) || src.ReadFile != nil && beside && !writtenTo(source) {
		return ""
	}
	name := ServiceName(path.Base(source))
	if name == "" {
		name = "files"
	}
	for free := name; ; free += "-2" {
		if !slices.Contains(taken, free) {
			return free
		}
	}
}
