# Makes the official Postgres image into one with Patroni, which keeps two
# copies of a database in step and changes over between them, and etcd, where
# it votes. Both come from the package archives the image already trusts:
# PostgreSQL's own, and Debian's.
set -eu
export DEBIAN_FRONTEND=noninteractive
apt-get update
# The series this was tried with; whatever there is once that is gone.
apt-get install -y --no-install-recommends 'patroni=4.1.*' python3-etcd etcd-server etcd-client ||
	apt-get install -y --no-install-recommends patroni python3-etcd etcd-server etcd-client
rm -rf /var/lib/apt/lists/*
patroni --version
etcd --version
etcdctl version
command -v gosu
