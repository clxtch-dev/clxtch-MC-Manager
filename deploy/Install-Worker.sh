#!/usr/bin/env bash
# Copyright (c) 2026 clxtch.dev
set -euo pipefail
umask 077

if (( $# != 5 || EUID != 0 )); then
  echo "Usage: sudo bash Install-Worker.sh WORKER_HOST PRIVATE_BIND_IP XFS_INSTANCE_DIR BACKUP_DIR WINDOWS_EXPORT_DIR" >&2
  exit 2
fi
worker_host=$1
bind_ip=$2
instance_root=$3
backup_root=$4
export_dir=$5
package=$(cd -- "$(dirname -- "$0")/.." && pwd)
agent_binary="$package/linux/clxtch-agent"

if [[ ! $worker_host =~ ^[a-zA-Z0-9][a-zA-Z0-9.-]*$ ||
      ! $bind_ip =~ ^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$ || $bind_ip == 0.0.0.0 || $bind_ip == 127.* ]]; then
  echo "Use a DNS name or IPv4 address and the worker's private IPv4 bind address." >&2
  exit 2
fi
for path in "$instance_root" "$backup_root" "$export_dir"; do
  if [[ ! $path =~ ^/[a-zA-Z0-9/_-]+$ || $(realpath -m -- "$path") != "$path" ]]; then
    echo "Use canonical absolute paths without spaces." >&2
    exit 2
  fi
done
if [[ $instance_root == "$backup_root" || $export_dir == "$instance_root" || $export_dir == "$backup_root" ]]; then
  echo "Use separate instance, backup and export directories." >&2
  exit 2
fi
for tool in docker openssl xfs_quota findmnt systemctl; do command -v "$tool" >/dev/null; done
if [[ ! -f $agent_binary || ! -f $package/deploy/clxtch-agent.service ]]; then
  echo "Extract the complete 0.0.3 bundle before installing the worker." >&2
  exit 2
fi
if [[ -e /etc/clxtch/agent.env || -e /etc/systemd/system/clxtch-agent.service ||
      -e /usr/local/bin/clxtch-agent || -e $export_dir ]]; then
  echo "The worker installation or export destination already exists." >&2
  exit 2
fi
mkdir -p -- "$instance_root" "$backup_root"
mount_point=$(findmnt --noheadings --raw --output TARGET --target "$instance_root")
quota_state=$(xfs_quota -x -c 'state -p' "$mount_point")
if [[ $quota_state != *'Accounting: ON'* || $quota_state != *'Enforcement: ON'* ]]; then
  echo "Mount the instance filesystem with XFS project quotas before installing." >&2
  exit 2
fi
docker info --format '{{.ServerVersion}}' >/dev/null
docker pull eclipse-temurin:21-jre
java_image=$(docker image inspect --format '{{index .RepoDigests 0}}' eclipse-temurin:21-jre)
if [[ ! $java_image =~ @sha256:[a-f0-9]{64}$ ]]; then
  echo "Could not resolve a pinned Java image." >&2
  exit 1
fi

stage=$(mktemp -d)
trap 'rm -f -- "$stage/ca.key" "$stage/ca.pem" "$stage/ca.srl" "$stage/agent.key" "$stage/agent.csr" "$stage/agent.pem" "$stage/agent.ext" "$stage/control.key" "$stage/control.csr" "$stage/control.pem" "$stage/control.ext"; rmdir -- "$stage"' EXIT
node_id=$(cat /proc/sys/kernel/random/uuid)
if [[ $worker_host =~ ^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  san="IP:$worker_host"
else
  san="DNS:$worker_host"
fi
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 1095 \
  -keyout "$stage/ca.key" -out "$stage/ca.pem" -subj '/CN=clxtch node transport CA' \
  -addext 'basicConstraints=critical,CA:TRUE,pathlen:0' -addext 'keyUsage=critical,keyCertSign,cRLSign'
printf 'subjectAltName=%s\nextendedKeyUsage=serverAuth\n' "$san" > "$stage/agent.ext"
printf 'extendedKeyUsage=clientAuth\n' > "$stage/control.ext"
for role in agent control; do
  openssl req -new -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes \
    -keyout "$stage/$role.key" -out "$stage/$role.csr" -subj "/CN=clxtch $role"
  openssl x509 -req -CA "$stage/ca.pem" -CAkey "$stage/ca.key" -CAserial "$stage/ca.srl" -CAcreateserial \
    -in "$stage/$role.csr" -out "$stage/$role.pem" -days 825 -sha256 -extfile "$stage/$role.ext"
done

fingerprint() {
  openssl x509 -in "$1" -outform DER | openssl dgst -sha256 -r | cut -d ' ' -f 1
}

install -d -m 0700 /etc/clxtch "$export_dir"
install -m 0755 "$agent_binary" /usr/local/bin/clxtch-agent
install -m 0600 "$stage/agent.key" /etc/clxtch/agent.key
install -m 0644 "$stage/agent.pem" /etc/clxtch/agent.pem
install -m 0644 "$stage/ca.pem" /etc/clxtch/agent-ca.pem
cat > /etc/clxtch/agent.env <<EOF
CLXTCH_NODE_ID=$node_id
CLXTCH_NODE_NAME="Minecraft worker"
CLXTCH_NODE_CPU_MILLIS=2000
CLXTCH_NODE_MEMORY_BYTES=2147483648
CLXTCH_NODE_DISK_BYTES=8589934592
CLXTCH_AGENT_LISTEN=$bind_ip:9443
CLXTCH_INSTANCE_ROOT=$instance_root
CLXTCH_BACKUP_ROOT=$backup_root
CLXTCH_AGENT_CA=/etc/clxtch/agent-ca.pem
CLXTCH_AGENT_CERT=/etc/clxtch/agent.pem
CLXTCH_AGENT_KEY=/etc/clxtch/agent.key
CLXTCH_CONTROL_CERT_SHA256=$(fingerprint "$stage/control.pem")
CLXTCH_JAVA_IMAGES='{"21":"$java_image"}'
EOF
install -m 0644 "$package/deploy/clxtch-agent.service" /etc/systemd/system/clxtch-agent.service
mkdir -p /etc/systemd/system/clxtch-agent.service.d
printf '[Service]\nReadWritePaths=\nReadWritePaths=%s %s\n' "$instance_root" "$backup_root" \
  > /etc/systemd/system/clxtch-agent.service.d/paths.conf

install -m 0600 "$stage/control.key" "$stage/control.pem" "$stage/ca.pem" "$export_dir/"
cat > "$export_dir/starter-worker.json" <<EOF
{
  "nodeId": "$node_id",
  "agentUrl": "https://$worker_host:9443",
  "gameHost": "$worker_host",
  "fingerprint": "$(fingerprint "$stage/agent.pem")",
  "caCertificate": "ca.pem",
  "clientCertificate": "control.pem",
  "clientKey": "control.key",
  "acceptEULA": false
}
EOF
systemctl daemon-reload
systemctl enable --now clxtch-agent.service
systemctl is-active --quiet clxtch-agent.service
printf 'Worker started. Transfer %s privately to the Windows panel administrator.\n' "$export_dir"
