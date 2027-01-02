package sysupdate

import (
	"bufio"
	"regexp"
	"slices"
	"strings"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
)

// instLine is what `apt-get -s` writes for each package it would install:
//
//	Inst libssl3 [3.0.2-0ubuntu1.10] (3.0.2-0ubuntu1.18 Ubuntu:22.04/jammy-updates, Ubuntu:22.04/jammy-security [amd64])
//
// The version in square brackets is missing for a package that is not
// installed yet, which another one asks for.
var instLine = regexp.MustCompile(`^Inst (\S+)(?: \[([^\]]*)\])? \((\S+) ?([^)]*)\)`)

// packageName is what the names of Debian packages may look like. Names go
// on apt-get's command line, so nothing else is let through.
var packageName = regexp.MustCompile(`^[a-z0-9][a-z0-9+.-]*(:[a-z0-9]+)?$`)

// maxUpdates bounds what a node reports.
const maxUpdates = 1000

// parseSimulation returns the updates of installed packages in the output of
// `apt-get -s upgrade`, security fixes first.
func parseSimulation(out string) []*agentv1.SystemUpdate {
	var ups []*agentv1.SystemUpdate
	for sc := bufio.NewScanner(strings.NewReader(out)); sc.Scan() && len(ups) < maxUpdates; {
		m := instLine.FindStringSubmatch(sc.Text())
		if m == nil || m[2] == "" || !packageName.MatchString(m[1]) {
			continue
		}
		ups = append(ups, &agentv1.SystemUpdate{
			Name: m[1], From: m[2], To: m[3], Security: isSecurity(m[4]), Docker: isDocker(m[1]),
		})
	}
	slices.SortStableFunc(ups, func(a, b *agentv1.SystemUpdate) int {
		if a.GetSecurity() != b.GetSecurity() {
			if a.GetSecurity() {
				return -1
			}
			return 1
		}
		return strings.Compare(a.GetName(), b.GetName())
	})
	return ups
}

// isSecurity reads where an update comes from: Ubuntu's and Debian's security
// archives are suites whose names end in -security.
func isSecurity(origin string) bool {
	for _, f := range strings.FieldsFunc(origin, func(r rune) bool { return r == ' ' || r == ',' }) {
		if strings.HasSuffix(f, "-security") || strings.HasPrefix(f, "Debian-Security:") {
			return true
		}
	}
	return false
}

// isDocker reports whether updating a package restarts Docker or what runs
// its containers, and with it every app.
func isDocker(name string) bool {
	name, _, _ = strings.Cut(name, ":")
	switch name {
	case "docker.io", "docker-ce", "docker-ce-cli", "containerd", "containerd.io", "runc":
		return true
	}
	return false
}

// pick returns the names of the updates that were asked for.
func pick(ups []*agentv1.SystemUpdate, securityOnly, docker bool) []string {
	var names []string
	for _, u := range ups {
		if (securityOnly && !u.GetSecurity()) || (u.GetDocker() && !docker) {
			continue
		}
		names = append(names, u.GetName())
	}
	return names
}
