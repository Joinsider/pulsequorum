#!/usr/bin/env bash
# Stops Keycloak and removes containers and volumes. The directory .generated/ is kept,
# and a new setup.sh uses the same credentials.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
cd "$HERE"

set -a
# Variables for Compose substitution, if present.
[[ -f .generated/credentials.env ]] && source .generated/credentials.env
set +a

podman compose -f "$HERE/compose.yaml" down --volumes
