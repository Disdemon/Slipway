# Starts one copy of the database under Patroni.
set -euo pipefail
say() { echo "slipway: $*"; }
keepers() { ETCDCTL_API=3 etcdctl --endpoints="$SLIPWAY_KEEPERS" --dial-timeout=3s --command-timeout=5s "$@"; }

install -d -m 700 -o postgres -g postgres /run/slipway
if [ ! -d "$PGDATA" ]; then
	mkdir -p "$PGDATA"
fi
chown postgres:postgres "$(dirname "$PGDATA")" "$PGDATA"
chmod 700 "$PGDATA"

# An answer means that most keepers are there and agree.
until cluster=$(keepers get --print-value-only "$SLIPWAY_SCOPE/initialize" 2>/run/slipway/keepers.log); do
	say "waiting for the keepers: $(tail -n 1 /run/slipway/keepers.log | cut -c 1-300)"
	sleep 2
done

if [ -s "$PGDATA/PG_VERSION" ]; then
	mine=$(LC_ALL=C pg_controldata "$PGDATA" | sed -n 's/^Database system identifier: *//p')
	if [ -n "$cluster" ] && [ "$cluster" != "$mine" ]; then
		say "The volume on this server holds another database than the main copy. Nothing was changed. Choose another server, or remove the volume."
		sleep 20
		exit 1
	fi
	# The role the other copy follows this one as. The rest of the file, and
	# whatever its owner put there, stays.
	if ! grep -q slipway_copies "$PGDATA/pg_hba.conf"; then
		printf '%s\n' '' '# The second copy that Slipway keeps.' \
			'host replication slipway_copies all scram-sha-256' \
			'host postgres slipway_copies all scram-sha-256' >>"$PGDATA/pg_hba.conf"
	fi
	if [ -z "$(keepers get --print-value-only "$SLIPWAY_SCOPE/config")" ]; then
		# Patroni sets these on both copies itself, to values of its own:
		# start from the ones the database has.
		python3 - >/run/slipway/shared.json <<'PY'
import json, os, subprocess
shared = json.loads(os.environ["SLIPWAY_SHARED"])
params = shared["postgresql"].setdefault("parameters", {})
for name in ("max_connections", "max_worker_processes", "max_wal_senders", "max_replication_slots",
             "max_prepared_transactions", "max_locks_per_transaction", "track_commit_timestamp", "wal_level"):
    got = subprocess.run(["gosu", "postgres", "postgres", "-D", os.environ["PGDATA"], "-C", name],
                         capture_output=True, text=True).stdout.strip()
    if got and got != "minimal":
        params[name] = got
print(json.dumps(shared))
PY
		keepers put "$SLIPWAY_SCOPE/config" "$(cat /run/slipway/shared.json)" >/dev/null
	fi
else
	# Only ever a copy of the main one, never a new database.
	while [ -z "$cluster" ]; do
		say "waiting for the main copy"
		sleep 3
		cluster=$(keepers get --print-value-only "$SLIPWAY_SCOPE/initialize" 2>/dev/null || true)
	done
fi

(umask 077 && printf '%s' "$SLIPWAY_PATRONI" >/run/slipway/patroni.json)
chown postgres:postgres /run/slipway/patroni.json
unset SLIPWAY_PATRONI SLIPWAY_SHARED
cd /
exec gosu postgres patroni /run/slipway/patroni.json
