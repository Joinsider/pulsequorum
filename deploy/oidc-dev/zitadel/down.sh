#!/usr/bin/env bash
# Removes the containers and volumes of the local Zitadel (the database is deleted).
# .generated/ is kept; a new ./setup.sh creates the instance anew and overwrites
# the bootstrap files and credentials. Development only.
set -euo pipefail

cd "$(dirname "$0")"

if [[ -f .generated/compose.env ]]; then
  podman-compose -f compose.yaml --env-file .generated/compose.env down --volumes
else
  podman-compose -f compose.yaml down --volumes
fi
