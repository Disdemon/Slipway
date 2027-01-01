# Starts one of the three keepers: an etcd that votes on which copy of the
# database is the main one.
set -euo pipefail
export ETCDCTL_API=3
say() { echo "dokforge: $*"; }
others() { etcdctl --endpoints="$KEEPER_OTHERS" --dial-timeout=3s --command-timeout=5s "$@"; }

state=new
if [ -n "${KEEPER_JOIN:-}" ] && [ ! -d "$KEEPER_DATA/etcd/member" ]; then
	# Take the place of the lost keeper of this name. Its number is freed
	# first: with two of three there, the vote still has a majority.
	state=existing
	until list=$(others member list 2>/dev/null); do
		say "waiting for the other keepers"
		sleep 2
	done
	old=$(printf '%s\n' "$list" | awk -F', ' -v peer="$KEEPER_PEER" '$4 == peer { print $1 }')
	if [ -n "$old" ]; then
		others member remove "$old"
	fi
	until others member add "$KEEPER_NAME" --peer-urls="$KEEPER_PEER"; do
		sleep 3
	done
fi

mkdir -p "$KEEPER_DATA/etcd"
chown -R postgres:postgres "$KEEPER_DATA"
chmod 700 "$KEEPER_DATA/etcd"
if [ "$(uname -m)" = aarch64 ]; then
	export ETCD_UNSUPPORTED_ARCH=arm64 # Debian 12's etcd asks for it
fi
# The keepers may be in different data centres: twice etcd's own patience and
# more. What they keep is tiny, and only the newest of it matters.
exec gosu postgres etcd \
	--name="$KEEPER_NAME" \
	--data-dir="$KEEPER_DATA/etcd" \
	--listen-peer-urls=http://0.0.0.0:2380 \
	--listen-client-urls=http://0.0.0.0:2379 \
	--initial-advertise-peer-urls="$KEEPER_PEER" \
	--advertise-client-urls="$KEEPER_CLIENT" \
	--initial-cluster="$KEEPER_MEMBERS" \
	--initial-cluster-token="$KEEPER_TOKEN" \
	--initial-cluster-state="$state" \
	--heartbeat-interval=250 \
	--election-timeout=2500 \
	--auto-compaction-mode=periodic \
	--auto-compaction-retention=1h \
	--logger=zap
