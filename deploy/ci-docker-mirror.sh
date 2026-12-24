#!/bin/sh
# Has a CI runner's Docker download Docker Hub's images from Google's public
# copy first. Runners share addresses, and Docker Hub limits how many images
# one address may download; checks failed with "toomanyrequests". Docker asks
# Docker Hub itself for what the copy does not have. For CI only.
set -eu

conf=/etc/docker/daemon.json
[ -s "$conf" ] || echo '{}' >"$conf"
new="$(jq '."registry-mirrors" = ["https://mirror.gcr.io"]' "$conf")"
printf '%s\n' "$new" >"$conf"
systemctl restart docker
docker info --format 'Docker Hub images come first from {{join .RegistryConfig.Mirrors ", "}}'
