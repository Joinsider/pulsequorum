#!/usr/bin/env bash
# Starts the local Zitadel and provisions it for Pulsequorum (OIDC, profile zitadel, tenancy multi).
# DEVELOPMENT ONLY. Idempotent: existing resources are reused. Passwords and bot secrets
# are regenerated on every run and written to .generated/ (chmod 600).
#
# Prerequisites: podman-compose, curl, jq, openssl.
set -euo pipefail

cd "$(dirname "$0")"
umask 077

readonly GEN=".generated"
readonly BOOT="$GEN/bootstrap"
readonly COMPOSE_ENV="$GEN/compose.env"
readonly PAT_FILE="$BOOT/iam-admin.pat"
readonly BASE="http://localhost:8082"
readonly LOGIN_HEALTH="http://localhost:3000/ui/v2/login/healthy"
readonly PROJECT_NAME="pulsequorum"
readonly SPA_NAME="pulsequorum-spa"
readonly SPA_REDIRECT="http://localhost:8080/auth/callback"
readonly SPA_POST_LOGOUT="http://localhost:8080/login"
readonly SPA_ORIGIN="http://localhost:8080"
readonly ROLES=(platform-admin tenant-admin tenant-editor tenant-viewer)
readonly GRANT_ROLES_JSON='["tenant-admin","tenant-editor","tenant-viewer"]'

COMPOSE=(podman-compose -f compose.yaml --env-file "$COMPOSE_ENV")

log() { printf '==> %s\n' "$*"; }
die() { printf 'ERROR: %s\n' "$*" >&2; exit 1; }
gen_password() { printf 'Aa1!%s' "$(openssl rand -hex 12)"; }

wait_for() { # URL TIMEOUT_SECONDS NAME
  local url="$1" timeout="$2" name="$3" i
  for ((i = 0; i < timeout; i += 2)); do
    if curl -fsS -m 5 -o /dev/null "$url" 2>/dev/null; then return 0; fi
    sleep 2
  done
  die "$name did not respond after ${timeout}s ($url). Logs: podman-compose -f compose.yaml logs"
}

# --- Secrets (only created on the first run; the master key must match the database) ---
mkdir -p "$BOOT"
chmod 700 "$GEN" "$BOOT"
if [[ ! -f "$COMPOSE_ENV" ]]; then
  log "creating master key and dev secrets in $COMPOSE_ENV"
  (
    echo "ZITADEL_MASTERKEY=$(openssl rand -hex 16)"
    echo "PG_PASSWORD=$(openssl rand -hex 24)"
    echo "DEV_ADMIN_PASSWORD=$(gen_password)"
    echo "LOGIN_SESSION_COOKIE_SECRET=$(openssl rand -hex 32)"
  ) > "$COMPOSE_ENV"
  chmod 600 "$COMPOSE_ENV"
fi

# --- Containers ---
log "starting containers (podman-compose up -d)"
"${COMPOSE[@]}" up -d
wait_for "$BASE/debug/ready" 240 "Zitadel"
wait_for "$LOGIN_HEALTH" 120 "Login V2"
for _ in $(seq 1 30); do
  [[ -s "$PAT_FILE" ]] && break
  sleep 1
done
[[ -s "$PAT_FILE" ]] || die "PAT missing: $PAT_FILE"
PAT_VALUE="$(cat "$PAT_FILE")"

# --- API helpers: RESP and HTTP_CODE are global variables (no subshell) ---
RESP=""
HTTP_CODE=""
ORG_HDR=() # optional: ORG_HDR=(-H "x-zitadel-orgid: ID") for v1 calls in the context of an organization
api_call() { # METHOD PATH [JSON]; returns 0 on 2xx
  local method="$1" path="$2" data="${3:-}" out code
  out="$(mktemp)"
  local -a args=(-sS -m 30 -o "$out" -w '%{http_code}' -X "$method"
    -H "Authorization: Bearer $PAT_VALUE" -H 'Content-Type: application/json' ${ORG_HDR[@]+"${ORG_HDR[@]}"})
  if [[ -n "$data" ]]; then args+=(--data-binary "$data"); fi
  if ! code="$(curl "${args[@]}" "$BASE$path")"; then
    rm -f "$out"; HTTP_CODE="000"; RESP=""; return 1
  fi
  RESP="$(cat "$out")"
  rm -f "$out"
  HTTP_CODE="$code"
  [[ "$code" =~ ^2 ]]
}
must() { # METHOD PATH [JSON]; aborts on error
  local method="$1" path="$2"
  if ! api_call "$@"; then
    die "API $method $path -> HTTP $HTTP_CODE: $RESP"
  fi
}
must_upd() { # like must, but "No changes" (Zitadel: failed_precondition) counts as success
  local method="$1" path="$2"
  if ! api_call "$@"; then
    if grep -q "No changes" <<<"$RESP"; then return 0; fi
    die "API $method $path -> HTTP $HTTP_CODE: $RESP"
  fi
}
jqr() {
  local filter="$1"
  jq -r "$filter" <<<"$RESP"
} # filter on RESP; for filters with arguments call jq directly

# --- Instance and platform organization ---
must GET /auth/v1/users/me
PLATFORM_ORG_ID="$(jqr '.user.details.resourceOwner')"
[[ -n "$PLATFORM_ORG_ID" && "$PLATFORM_ORG_ID" != null ]] || die "platform organization could not be determined"
log "platform organization: $PLATFORM_ORG_ID"

ensure_org() { # NAME -> ORG_ID
  local name="$1"
  must POST /v2/organizations/_search "$(jq -nc --arg n "$name" \
    '{queries:[{nameQuery:{name:$n,method:"TEXT_QUERY_METHOD_EQUALS"}}]}')"
  ORG_ID="$(jqr '.result[0].id // empty')"
  if [[ -z "$ORG_ID" ]]; then
    must POST /v2/organizations "$(jq -nc --arg n "$name" '{name:$n}')"
    ORG_ID="$(jqr '.organizationId')"
    log "organization $name created"
  fi
}
ensure_org acme
ACME_ORG_ID="$ORG_ID"
ensure_org globex
GLOBEX_ORG_ID="$ORG_ID"
ensure_org initech
INITECH_ORG_ID="$ORG_ID"

# --- Project, roles, Assert Roles on Authentication ---
must POST /zitadel.project.v2.ProjectService/ListProjects "$(jq -nc --arg n "$PROJECT_NAME" \
  '{filters:[{projectNameFilter:{projectName:$n,method:"TEXT_FILTER_METHOD_EQUALS"}}]}')"
PROJECT_ID="$(jqr '.projects[0].projectId // empty')"
if [[ -z "$PROJECT_ID" ]]; then
  must POST /zitadel.project.v2.ProjectService/CreateProject "$(jq -nc --arg o "$PLATFORM_ORG_ID" --arg n "$PROJECT_NAME" \
    '{organizationId:$o,name:$n,projectRoleAssertion:true}')"
  PROJECT_ID="$(jqr '.projectId')"
  log "project $PROJECT_NAME created"
fi
must_upd POST /zitadel.project.v2.ProjectService/UpdateProject \
  "$(jq -nc --arg p "$PROJECT_ID" '{projectId:$p,projectRoleAssertion:true}')"

must POST /zitadel.project.v2.ProjectService/ListProjectRoles "$(jq -nc --arg p "$PROJECT_ID" '{projectId:$p}')"
EXISTING_ROLES="$(jqr '.projectRoles[]?.key')"
for role in "${ROLES[@]}"; do
  if grep -qx "$role" <<<"$EXISTING_ROLES"; then continue; fi
  must POST /zitadel.project.v2.ProjectService/AddProjectRole \
    "$(jq -nc --arg p "$PROJECT_ID" --arg r "$role" '{projectId:$p,roleKey:$r,displayName:$r}')"
  log "role $role created"
done

# --- OIDC application (SPA, PKCE, no client secret) ---
SPA_CFG="$(jq -nc --arg r "$SPA_REDIRECT" --arg l "$SPA_POST_LOGOUT" --arg o "$SPA_ORIGIN" '{
  redirectUris:[$r], postLogoutRedirectUris:[$l], additionalOrigins:[$o],
  responseTypes:["OIDC_RESPONSE_TYPE_CODE"],
  grantTypes:["OIDC_GRANT_TYPE_AUTHORIZATION_CODE","OIDC_GRANT_TYPE_REFRESH_TOKEN"],
  applicationType:"OIDC_APP_TYPE_USER_AGENT", authMethodType:"OIDC_AUTH_METHOD_TYPE_NONE",
  version:"OIDC_VERSION_1_0", developmentMode:true,
  accessTokenType:"OIDC_TOKEN_TYPE_JWT", accessTokenRoleAssertion:true }')"

must POST /zitadel.application.v2.ApplicationService/ListApplications \
  "$(jq -nc --arg p "$PROJECT_ID" '{filters:[{projectIdFilter:{projectId:$p}}]}')"
SPA_APP_ID="$(jq -r --arg n "$SPA_NAME" '[.applications[]? | select(.name==$n) | .applicationId][0] // empty' <<<"$RESP")"
if [[ -z "$SPA_APP_ID" ]]; then
  must POST /zitadel.application.v2.ApplicationService/CreateApplication "$(jq -nc --arg p "$PROJECT_ID" \
    --arg n "$SPA_NAME" --argjson c "$SPA_CFG" '{projectId:$p,name:$n,oidcConfiguration:$c}')"
  log "application $SPA_NAME created"
else
  must_upd POST /zitadel.application.v2.ApplicationService/UpdateApplication "$(jq -nc --arg p "$PROJECT_ID" \
    --arg a "$SPA_APP_ID" --argjson c "$SPA_CFG" '{projectId:$p,applicationId:$a,oidcConfiguration:$c}')"
  log "application $SPA_NAME updated"
fi
must POST /zitadel.application.v2.ApplicationService/ListApplications \
  "$(jq -nc --arg p "$PROJECT_ID" '{filters:[{projectIdFilter:{projectId:$p}}]}')"
SPA_CLIENT_ID="$(jq -r --arg n "$SPA_NAME" '[.applications[]? | select(.name==$n) | .oidcConfiguration.clientId][0] // empty' <<<"$RESP")"
[[ -n "$SPA_CLIENT_ID" ]] || die "client ID of the SPA not found"

# --- Instance default: access token lifetime 15 min ---
must GET /admin/v1/settings/oidc
CUR_OIDC="$RESP"
must_upd PUT /admin/v1/settings/oidc "$(jq -nc --argjson c "$CUR_OIDC" '{
  accessTokenLifetime:"900s",
  idTokenLifetime:$c.settings.idTokenLifetime,
  refreshTokenIdleExpiration:$c.settings.refreshTokenIdleExpiration,
  refreshTokenExpiration:$c.settings.refreshTokenExpiration }')"
log "instance: accessTokenLifetime = 900s"

# --- Project grants to organizations (without platform-admin) ---
# ensure_project_grant ORG_ID: creates the grant or updates it (409 = already exists)
ensure_project_grant() {
  local org="$1" body
  body="$(jq -nc --arg p "$PROJECT_ID" --arg o "$org" --argjson r "$GRANT_ROLES_JSON" \
    '{projectId:$p,grantedOrganizationId:$o,roleKeys:$r}')"
  if api_call POST /zitadel.project.v2.ProjectService/CreateProjectGrant "$body"; then
    log "project grant to $org created"
  elif [[ "$HTTP_CODE" == "409" ]]; then
    must_upd POST /zitadel.project.v2.ProjectService/UpdateProjectGrant "$body"
    log "project grant to $org updated"
  else
    die "CreateProjectGrant -> HTTP $HTTP_CODE: $RESP"
  fi
}
ensure_project_grant "$ACME_ORG_ID"
ensure_project_grant "$GLOBEX_ORG_ID"
# initech deliberately gets NO grant (negative test: token without project role)

# --- Humans: ensure_human USERNAME ORG_ID FIRSTNAME LASTNAME EMAIL -> USER_ID, USER_PASSWORD ---
ensure_human() {
  local username="$1" org="$2" given="$3" family="$4" email="$5"
  USER_PASSWORD="$(gen_password)"
  must POST /v2/users "$(jq -nc --arg u "$username" \
    '{queries:[{userNameQuery:{userName:$u,method:"TEXT_QUERY_METHOD_EQUALS"}}]}')"
  USER_ID="$(jqr '.result[0].userId // empty')"
  if [[ -z "$USER_ID" ]]; then
    must POST /v2/users/human "$(jq -nc --arg u "$username" --arg o "$org" --arg g "$given" --arg f "$family" \
      --arg e "$email" --arg pw "$USER_PASSWORD" '{
        username:$u, organization:{orgId:$o},
        profile:{givenName:$g, familyName:$f, displayName:($g+" "+$f)},
        email:{email:$e, isVerified:true},
        password:{password:$pw, changeRequired:false} }')"
    USER_ID="$(jqr '.userId')"
    log "human $username created"
  else
    must POST "/v2/users/$USER_ID/password" "$(jq -nc --arg pw "$USER_PASSWORD" \
      '{newPassword:{password:$pw, changeRequired:false}}')"
    log "password for $username reset"
  fi
}

ADMIN_EMAIL="admin@platform.example.test"
EDITOR_EMAIL="editor@acme.example.test"
ensure_human "$ADMIN_EMAIL" "$PLATFORM_ORG_ID" Platform Admin "$ADMIN_EMAIL"
ADMIN_ID="$USER_ID"
ADMIN_PW="$USER_PASSWORD"
ensure_human "$EDITOR_EMAIL" "$ACME_ORG_ID" Acme Editor "$EDITOR_EMAIL"
EDITOR_ID="$USER_ID"
EDITOR_PW="$USER_PASSWORD"

# --- Machine users: ensure_machine USERNAME ORG_ID -> MACHINE_ID (token type JWT) ---
ensure_machine() {
  local username="$1" org="$2"
  must POST /v2/users "$(jq -nc --arg u "$username" \
    '{queries:[{userNameQuery:{userName:$u,method:"TEXT_QUERY_METHOD_EQUALS"}}]}')"
  MACHINE_ID="$(jqr '.result[0].userId // empty')"
  if [[ -z "$MACHINE_ID" ]]; then
    must POST /v2/users/new "$(jq -nc --arg u "$username" --arg o "$org" '{
      username:$u, organizationId:$o,
      machine:{name:$u, accessTokenType:"ACCESS_TOKEN_TYPE_JWT"} }')"
    MACHINE_ID="$(jqr '.id')" # CreateUserResponse returns "id", AddHumanUser returns "userId"
    log "machine user $username created"
  else
    must_upd PATCH "/v2/users/$MACHINE_ID" '{"machine":{"accessTokenType":"ACCESS_TOKEN_TYPE_JWT"}}'
    log "machine user $username exists, token type JWT set"
  fi
}

ensure_machine platform-bot "$PLATFORM_ORG_ID"
PLATFORM_BOT_ID="$MACHINE_ID"
ensure_machine acme-bot "$ACME_ORG_ID"
ACME_BOT_ID="$MACHINE_ID"
ensure_machine platform-admin-bot "$PLATFORM_ORG_ID"
PLATFORM_ADMIN_BOT_ID="$MACHINE_ID"
ensure_machine acme-admin-bot "$ACME_ORG_ID"
ACME_ADMIN_BOT_ID="$MACHINE_ID"
ensure_machine globex-admin-bot "$GLOBEX_ORG_ID"
GLOBEX_ADMIN_BOT_ID="$MACHINE_ID"
ensure_machine initech-bot "$INITECH_ORG_ID"
INITECH_BOT_ID="$MACHINE_ID"

# bot_secret MACHINE_ID [ORG_ID] -> BOT_CLIENT_ID, BOT_SECRET (client credentials, new on every run).
# The v2 API does not return a client ID; v1 PUT /management/v1/users/{id}/secret returns clientId
# (for machine users the user name, not the user ID) and clientSecret.
# If the machine user is not in the default organization, x-zitadel-orgid is set.
bot_secret() {
  local machine_id="$1" org_id="${2:-}"
  if [[ -n "$org_id" ]]; then ORG_HDR=(-H "x-zitadel-orgid: $org_id"); fi
  must PUT "/management/v1/users/$machine_id/secret" '{}'
  ORG_HDR=()
  BOT_CLIENT_ID="$(jqr '.clientId')"
  BOT_SECRET="$(jqr '.clientSecret')"
  [[ -n "$BOT_CLIENT_ID" ]] || die "client ID of the bot is missing"
}
bot_secret "$PLATFORM_BOT_ID"
PLATFORM_BOT_CLIENT_ID="$BOT_CLIENT_ID"; PLATFORM_BOT_SECRET="$BOT_SECRET"
bot_secret "$ACME_BOT_ID" "$ACME_ORG_ID"
ACME_BOT_CLIENT_ID="$BOT_CLIENT_ID"; ACME_BOT_SECRET="$BOT_SECRET"
bot_secret "$PLATFORM_ADMIN_BOT_ID"
PLATFORM_ADMIN_BOT_CLIENT_ID="$BOT_CLIENT_ID"; PLATFORM_ADMIN_BOT_SECRET="$BOT_SECRET"
bot_secret "$ACME_ADMIN_BOT_ID" "$ACME_ORG_ID"
ACME_ADMIN_BOT_CLIENT_ID="$BOT_CLIENT_ID"; ACME_ADMIN_BOT_SECRET="$BOT_SECRET"
bot_secret "$GLOBEX_ADMIN_BOT_ID" "$GLOBEX_ORG_ID"
GLOBEX_ADMIN_BOT_CLIENT_ID="$BOT_CLIENT_ID"; GLOBEX_ADMIN_BOT_SECRET="$BOT_SECRET"
bot_secret "$INITECH_BOT_ID" "$INITECH_ORG_ID"
INITECH_BOT_CLIENT_ID="$BOT_CLIENT_ID"; INITECH_BOT_SECRET="$BOT_SECRET"

# --- Authorizations ---
# grant USER_ID ORG_ID ROLES_JSON
grant() {
  local user_id="$1" org_id="$2" roles_json="$3" body
  body="$(jq -nc --arg u "$user_id" --arg p "$PROJECT_ID" --arg o "$org_id" --argjson r "$roles_json" \
    '{userId:$u, projectId:$p, organizationId:$o, roleKeys:$r}')"
  if api_call POST /zitadel.authorization.v2.AuthorizationService/CreateAuthorization "$body"; then
    log "authorization $roles_json for user $user_id created"
  elif [[ "$HTTP_CODE" == "409" ]]; then
    log "authorization $roles_json for user $user_id already exists"
  else
    die "CreateAuthorization -> HTTP $HTTP_CODE: $RESP"
  fi
}
grant "$ADMIN_ID" "$PLATFORM_ORG_ID" '["platform-admin"]'
grant "$EDITOR_ID" "$ACME_ORG_ID" '["tenant-editor"]'
grant "$PLATFORM_BOT_ID" "$PLATFORM_ORG_ID" '["tenant-admin"]'
grant "$ACME_BOT_ID" "$ACME_ORG_ID" '["tenant-viewer"]'
grant "$PLATFORM_ADMIN_BOT_ID" "$PLATFORM_ORG_ID" '["platform-admin"]'
grant "$ACME_ADMIN_BOT_ID" "$ACME_ORG_ID" '["tenant-admin"]'
grant "$GLOBEX_ADMIN_BOT_ID" "$GLOBEX_ORG_ID" '["tenant-admin"]'
# initech-bot: deliberately without authorization (negative test)

# --- Output files (secrets only here, chmod 600) ---
# write_env FILE: reads KEY=VALUE lines from stdin
write_env() {
  local file="$1" tmp
  tmp="$(mktemp "$GEN/.tmp.XXXXXX")"
  cat > "$tmp"
  chmod 600 "$tmp"
  mv "$tmp" "$file"
}

ISSUER="$(curl -fsS -m 10 "$BASE/.well-known/openid-configuration" | jq -r '.issuer')"
[[ -n "$ISSUER" && "$ISSUER" != null ]] || die "issuer not found in the discovery document"

write_env "$GEN/ids.env" <<IDS
ACME_ORG_ID=$ACME_ORG_ID
GLOBEX_ORG_ID=$GLOBEX_ORG_ID
INITECH_ORG_ID=$INITECH_ORG_ID
PLATFORM_ORG_ID=$PLATFORM_ORG_ID
PROJECT_ID=$PROJECT_ID
SPA_CLIENT_ID=$SPA_CLIENT_ID
IDS

write_env "$GEN/bots.env" <<BOTS
PLATFORM_BOT_CLIENT_ID=$PLATFORM_BOT_CLIENT_ID
PLATFORM_BOT_CLIENT_SECRET=$PLATFORM_BOT_SECRET
ACME_BOT_CLIENT_ID=$ACME_BOT_CLIENT_ID
ACME_BOT_CLIENT_SECRET=$ACME_BOT_SECRET
PLATFORM_ADMIN_BOT_CLIENT_ID=$PLATFORM_ADMIN_BOT_CLIENT_ID
PLATFORM_ADMIN_BOT_CLIENT_SECRET=$PLATFORM_ADMIN_BOT_SECRET
ACME_ADMIN_BOT_CLIENT_ID=$ACME_ADMIN_BOT_CLIENT_ID
ACME_ADMIN_BOT_CLIENT_SECRET=$ACME_ADMIN_BOT_SECRET
GLOBEX_ADMIN_BOT_CLIENT_ID=$GLOBEX_ADMIN_BOT_CLIENT_ID
GLOBEX_ADMIN_BOT_CLIENT_SECRET=$GLOBEX_ADMIN_BOT_SECRET
INITECH_BOT_CLIENT_ID=$INITECH_BOT_CLIENT_ID
INITECH_BOT_CLIENT_SECRET=$INITECH_BOT_SECRET
BOTS

write_env "$GEN/users.env" <<USERS
ADMIN_EMAIL=$ADMIN_EMAIL
ADMIN_PASSWORD=$ADMIN_PW
EDITOR_EMAIL=$EDITOR_EMAIL
EDITOR_PASSWORD=$EDITOR_PW
USERS

write_env "$GEN/pulsequorum.env" <<APP
AUTH_MODE=oidc
OIDC_PROFILE=zitadel
OIDC_TENANCY=multi
OIDC_ISSUER=$ISSUER
OIDC_AUDIENCE=$PROJECT_ID
OIDC_CLIENT_IDS=$SPA_CLIENT_ID,$PLATFORM_BOT_CLIENT_ID,$ACME_BOT_CLIENT_ID,$PLATFORM_ADMIN_BOT_CLIENT_ID,$ACME_ADMIN_BOT_CLIENT_ID,$GLOBEX_ADMIN_BOT_CLIENT_ID,$INITECH_BOT_CLIENT_ID
ZITADEL_PLATFORM_ORG_ID=$PLATFORM_ORG_ID
OIDC_INSECURE_HTTP=true
OIDC_MAX_TOKEN_TTL=1h
APP

log "done. Issuer: $ISSUER"
log "Console: $BASE/ui/console (user zitadel-admin, password: DEV_ADMIN_PASSWORD in $COMPOSE_ENV)"
log "environment for Pulsequorum: $GEN/pulsequorum.env"
log "Bot tokens: ./token.sh platform-bot|acme-bot|platform-admin-bot|acme-admin-bot|globex-admin-bot|initech-bot"
