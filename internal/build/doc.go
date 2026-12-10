// Package build runs image builds on builder nodes: a BuildKit daemon in a
// container, capped by the builder's limits, builds a git commit with its
// Dockerfile and the image goes straight into the node's Docker. See
// docs/adr/0007-builds-from-git.md.
package build
