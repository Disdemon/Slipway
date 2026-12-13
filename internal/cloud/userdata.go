package cloud

import (
	"fmt"
	"strings"
)

// UserData is the cloud-init script a new server boots with: it runs the
// installer in join mode, which installs Docker and slip-agent and joins the
// server with a one-use token. installCommand is the command a join token's
// IssuedToken gives, such as
// "curl -fsSL https://…/install.sh | sudo sh -s -- join --server … --token …".
func UserData(installCommand string) string {
	// cloud-init runs the script as root, so sudo is not needed (nor always
	// installed).
	cmd := strings.Replace(installCommand, "| sudo sh", "| sh", 1)
	return fmt.Sprintf(`#!/bin/sh
# Written by Slipway: install slip-agent and join this server.
set -e
for i in 1 2 3 4 5; do
  if %s; then exit 0; fi
  echo "slipway: install failed, retrying in 20s" >&2
  sleep 20
done
exit 1
`, cmd)
}
