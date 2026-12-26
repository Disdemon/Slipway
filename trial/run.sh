#!/bin/bash
# What does it cost to count traffic between containers, and is it right?
uname -r; docker --version; stat -fc %T /sys/fs/cgroup
go build -o /tmp/counter ./trial
docker network create --subnet 10.240.5.0/26 a >/dev/null
docker network create --subnet 10.240.5.64/26 b >/dev/null
docker run -d --name srv --network a --ip 10.240.5.10 redis:7-alpine redis-server --save "" >/dev/null
docker run -d --name cli --network a --ip 10.240.5.20 redis:7-alpine sleep infinity >/dev/null
docker run -d --name web --network a --ip 10.240.5.30 nginx:alpine >/dev/null
docker exec web sh -c 'head -c 1000000 /dev/zero > /usr/share/nginx/html/one'
sleep 3
echo "--- does the kernel's connection table see one bridge?"
sysctl net.bridge.bridge-nf-call-iptables net.netfilter.nf_conntrack_acct net.netfilter.nf_conntrack_max 2>&1
docker exec cli wget -qO /dev/null http://10.240.5.30/one
sudo sh -c 'cat /proc/net/nf_conntrack 2>/dev/null' | grep -c "src=10.240.5.20" || true
rm -f /tmp/in; mkfifo /tmp/in; sudo /tmp/counter < /tmp/in > /tmp/out 2>&1 &
exec 9>/tmp/in; sleep 1
take() { echo "$1" >&9; sleep 0.5; }
take start
echo "--- right? 200 files of 1,000,000 bytes, a connection each"
docker exec cli sh -c 'for i in $(seq 200); do wget -qO /dev/null http://10.240.5.30/one; done'
take files
echo "sockets: what is left to read of those 200 (bytes are in open sockets only)"
sudo nsenter -t $(docker inspect -f '{{.State.Pid}}' cli) -n ss -tan state time-wait | wc -l
sudo nsenter -t $(docker inspect -f '{{.State.Pid}}' web) -n ss -tan state time-wait | wc -l
echo "--- one kept connection"
docker exec cli redis-benchmark -h 10.240.5.10 -c 1 -n 20000 -t set -d 100 --csv
take redis
exec 9>&-; sleep 1; cat /tmp/out
sudo sysctl -w kernel.bpf_stats_enabled=1 >/dev/null
bench() { docker exec cli redis-benchmark -h 10.240.5.10 -c 50 -n 400000 -t get --csv | tail -1 | cut -d, -f2; }
bulk() { docker exec cli sh -c 'for i in 1 2 3 4 5 6 7 8; do cat /dev/null; done; s=$(date +%s%N); for i in $(seq 60); do wget -qO /dev/null http://10.240.5.30/big; done; e=$(date +%s%N); echo $(( 60*100*1000 / ((e-s)/1000000) )) MB/s'; }
docker exec web sh -c 'head -c 100000000 /dev/zero > /usr/share/nginx/html/big'
echo "--- cost: small requests a second, and bulk, without and with"
for i in 1 2 3; do
  echo "without $(bench) $(bulk)"
  rm -f /tmp/in; mkfifo /tmp/in; sudo /tmp/counter < /tmp/in > /dev/null 2>&1 & exec 9>/tmp/in; sleep 1
  echo "with    $(bench) $(bulk)"
  sudo cat /proc/$(pgrep -x counter | tail -1)/fdinfo/* 2>/dev/null | grep -E "run_time_ns|run_cnt" | paste - - | awk '$4>0{print "  each packet:", $2/$4, "ns over", $4}'
  exec 9>&-; sleep 1
done
echo "left after a kill:"; rm -f /tmp/in; mkfifo /tmp/in; sudo /tmp/counter < /tmp/in >/dev/null 2>&1 & exec 9>/tmp/in; sleep 1; sudo pkill -9 -x counter; sleep 1; sudo bpftool cgroup show /sys/fs/cgroup 2>&1 | grep -c slw_links
echo "--- old agent: sampling sockets of one container"; time sudo nsenter -t $(docker inspect -f '{{.State.Pid}}' cli) -n ss -tan | wc -l
exit 0
