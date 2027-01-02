#!/bin/sh
# Prints the install.sh arguments the CI tests need on this machine: none on
# most, and --address 127.0.0.1 where something else already has port 443 on
# another address. Some GitHub runners do: their own outbound-proxy listens on
# 127.0.0.2:443 (https://github.com/actions/runner-images/issues/15496).
set -eu
if ss -Hltn 'sport = :443' | grep -q .; then
	echo "port 443 is partly taken here, so DokForge is installed on 127.0.0.1 only:" >&2
	ss -Hltnp 'sport = :443' >&2
	echo "--address 127.0.0.1"
fi
