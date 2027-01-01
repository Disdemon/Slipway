# Starts one copy of the database under Patroni.
set -euo pipefail
say() { echo "dokforge: $*"; }
keepers() { ETCDCTL_API=3 etcdctl --endpoints="$DOKFORGE_KEEPERS" --dial-timeout=3s --command-timeout=5s "$@"; }

install -d -m 700 -o postgres -g postgres /run/dokforge
if [ ! -d "$PGDATA" ]; then
	mkdir -p "$PGDATA"
fi
chown postgres:postgres "$(dirname "$PGDATA")" "$PGDATA"
chmod 700 "$PGDATA"

# An answer means that most keepers are there and agree.
until cluster=$(keepers get --print-value-only "$DOKFORGE_SCOPE/initialize" 2>/run/dokforge/keepers.log); do
	say "waiting for the keepers: $(tail -n 1 /run/dokforge/keepers.log | cut -c 1-300)"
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
	if ! grep -q dokforge_copies "$PGDATA/pg_hba.conf"; then
		printf '%s\n' '' '# The second copy that DokForge keeps.' \
			'host replication dokforge_copies all scram-sha-256' \
			'host postgres dokforge_copies all scram-sha-256' >>"$PGDATA/pg_hba.conf"
	fi
	if [ -z "$(keepers get --print-value-only "$DOKFORGE_SCOPE/config")" ]; then
		# Patroni sets these on both copies itself, to values of its own:
		# start from the ones the database has.
		python3 - >/run/dokforge/shared.json <<'PY'
import json, os, subprocess
shared = json.loads(os.environ["DOKFORGE_SHARED"])
params = shared["postgresql"].setdefault("parameters", {})
for name in ("max_connections", "max_worker_processes", "max_wal_senders", "max_replication_slots",
             "max_prepared_transactions", "max_locks_per_transaction", "track_commit_timestamp", "wal_level"):
    got = subprocess.run(["gosu", "postgres", "postgres", "-D", os.environ["PGDATA"], "-C", name],
                         capture_output=True, text=True).stdout.strip()
    if got and got != "minimal":
        params[name] = got
print(json.dumps(shared))
PY
		keepers put "$DOKFORGE_SCOPE/config" "$(cat /run/dokforge/shared.json)" >/dev/null
	fi
else
	# Only ever a copy of the main one, never a new database.
	while [ -z "$cluster" ]; do
		say "waiting for the main copy"
		sleep 3
		cluster=$(keepers get --print-value-only "$DOKFORGE_SCOPE/initialize" 2>/dev/null || true)
	done
fi

(umask 077 && printf '%s' "$DOKFORGE_PATRONI" >/run/dokforge/patroni.json)
chown postgres:postgres /run/dokforge/patroni.json
unset DOKFORGE_PATRONI DOKFORGE_SHARED
cd /
exec gosu postgres patroni /run/dokforge/patroni.json
