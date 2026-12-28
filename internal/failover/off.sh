# Starts Postgres alone again, after it was one of two copies: Patroni keeps
# the settings it found in postgresql.base.conf, and would leave ones that
# make every write wait for a second copy that is gone.
set -eu
if [ -n "${PGDATA:-}" ] && [ -f "$PGDATA/postgresql.base.conf" ]; then
	mv -f "$PGDATA/postgresql.base.conf" "$PGDATA/postgresql.conf"
	rm -f "$PGDATA/standby.signal" "$PGDATA/recovery.signal" "$PGDATA/patroni.dynamic.json"
	# What the other copy had not read yet would be kept for it for ever.
	rm -rf "$PGDATA"/pg_replslot/*_copy_[0-9]*
fi
exec docker-entrypoint.sh "$@"
