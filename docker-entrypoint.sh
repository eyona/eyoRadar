#!/bin/sh
# Ensure the (bind-mounted) data directory is writable by the unprivileged
# eyoradar user, then drop root before running the service. Running as root only
# long enough to fix ownership keeps the SQLite file owned by a non-root user.
set -e

if [ "$(id -u)" = "0" ]; then
    chown -R eyoradar:eyoradar /data 2>/dev/null || true
    exec su-exec eyoradar /usr/local/bin/eyoradar "$@"
fi

exec /usr/local/bin/eyoradar "$@"
