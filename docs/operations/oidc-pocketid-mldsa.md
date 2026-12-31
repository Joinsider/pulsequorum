# Tutorial: ML-DSA-65 access tokens in Pocket ID for Pulsequorum

> **Status: not yet verified.** This tutorial is based on the source code of Pocket ID 3.6.0 (ADR 0050). It has **not yet been checked against a running Pocket ID instance**. Verify each step on a test instance first, and note any difference in the tutorial.

This tutorial enables post-quantum signatures for the access token of Pulsequorum only. Other applications at the same Pocket ID instance keep their current signing. The steps follow ADR 0050, option 2A: the access token is signed with ML-DSA-65, while the ID token stays RS256. Background and the general setup are in [oidc.md](oidc.md), section 6.

## Requirements

- **Pocket ID 3.6.0 or newer.** Older versions do not offer ML-DSA per API.
- **A Pulsequorum build that contains ADR 0050.** Earlier builds neither know `OIDC_RESOURCE` nor accept `ML-DSA-65`; no release up to `v0.0.7` contains it. Update **all voters first**, and only then change the environment (step 2).
- **A working Pocket ID setup as in [oidc.md](oidc.md), section 6**: the client for the SPA exists, sign-in works, and the roles come from `groups`.

**Do not change these settings:**

- The client's **Signing algorithm** stays at **Default (RS256)**. If you set ML-DSA there, the ID token is signed with ML-DSA as well. The SPA cannot verify that, and sign-in fails.
- The **instance signing key** stays as it is. Do not run `pocket-id key-rotate`. It would change the key of every application.

## Overview

| Step | Where | What |
| --- | --- | --- |
| 1 | Pocket ID | Create an API for Pulsequorum, grant it to the client |
| 2 | Pulsequorum | Set the variables on every voter and the external frontend, restart |
| 3 | Pocket ID | Set the API's signing algorithm to ML-DSA-65 |
| 4 | Browser | Check the algorithm of the access token |
| 5 | Pulsequorum | Allow only ML-DSA-65 and restart |

The order matters. Steps 1 and 2 are done while the access token is still RS256, so a mistake there is visible without ML-DSA. Only step 3 changes the token. Step 5 is last, because until then the voters still accept RS256 tokens that were issued before step 3.

## Step 1: Create the API in Pocket ID

1. Open **Administration → APIs**. If the menu item is missing, enable the APIs feature under **Administration → Configuration → Features** (see Pocket ID's documentation).
2. Create a new API:
   - **Name:** for example `Pulsequorum`.
   - **Resource URI:** the public address of the voters with the path `/api`, for example `https://monitor.example.com/api`.
   - The Resource URI must **not** be the issuer URL of Pocket ID, nor the issuer URL with `/api` appended. It must also **not** be equal to a client ID.
3. Open the **Permissions** tab and add **one** permission with the key `access`.
4. Open the **Clients** tab and add the Pulsequorum client (the SPA client from section 6 of [oidc.md](oidc.md)):
   - **On behalf of people:** on.
   - Tick `access`.
   - **As itself:** off.
5. Keep the API's signing algorithm on the default for now. Do not change it yet.

## Step 2: Set the variables in Pulsequorum

Set these variables on **every voter**, and on the external frontend (`pulsequorum frontend` or the nginx image) if you use one. Replace the placeholders with your values.

```bash
AUTH_MODE=oidc
OIDC_PROFILE=generic
OIDC_ISSUER=https://id.example.com
OIDC_RESOURCE=https://monitor.example.com/api
OIDC_AUDIENCE=https://monitor.example.com/api
OIDC_CLIENT_IDS=<client ID of the SPA, unchanged>
OIDC_ALGORITHMS=RS256,ML-DSA-65
OIDC_SCOPES="openid profile email groups offline_access access"
# role variables (OIDC_ROLES_SOURCE, OIDC_ROLES_CLAIM, OIDC_ROLE_MAP) stay unchanged
```

- `OIDC_RESOURCE` and `OIDC_AUDIENCE` must be **exactly** the same URI. The voters refuse to start otherwise. The value is an absolute URI without a fragment.
- `OIDC_CLIENT_IDS` does not change.
- The frontend needs `OIDC_RESOURCE` and `OIDC_SCOPES` with `access`. It does not check the audience.

Restart the voters **one after another**, as described in [cluster.md](cluster.md#updating-the-cluster-rolling-update).

> **Mixed configuration during the restart.** While the voters differ in their configuration, some requests get `401`. This is expected. Existing sessions keep the old audience, even after a refresh. **Every user must sign out and sign in again** once all voters and the frontend are updated.

## Step 3: Sign in once, then set the algorithm

1. Sign out of Pulsequorum and sign in again. Check that the app works. The access token is still RS256 at this point, because the API still uses the default algorithm.
2. In Pocket ID, open the API, go to the **General** tab, and in the **Tokens** card set **Signing algorithm** to **ML-DSA-65**.
3. Sign out of Pulsequorum and sign in again, so that the new access token is issued.

## Step 4: Verify the algorithm of the access token

The access token is a live credential. **Never paste it into a website.** Use only the local commands below.

1. Open the browser's developer tools and select the **Network** tab.
2. Trigger any request to `/api/v1/...`, for example by opening the dashboard.
3. Select the request, open the **Request Headers**, and copy the value of the `Authorization` header **without** the prefix `Bearer `.
4. Copy the token to the clipboard. On macOS, run in a terminal:

   ```bash
   printf '%s==' "$(pbpaste | cut -d. -f1)" | tr '_-' '/+' | base64 -D; echo
   ```

   The command decodes the header of the JWT (the first part before the first dot). The `==` at the end is padding; surplus padding is ignored, and warnings about padding can be ignored.

5. The output must contain `"alg":"ML-DSA-65"`. Example output of the header:

   ```json
   {"alg":"ML-DSA-65","typ":"at+jwt","kid":"..."}
   ```

6. Clear the clipboard after the check.

The **ID token is not sent to the API** and stays RS256 by design. Do not use it for this check.

If the header still shows `RS256`, the API setting from step 3 was not applied, or the token was issued before it. Sign out and sign in again, then repeat the check.

## Step 5: Accept only ML-DSA-65 for access tokens

Only after step 4 has shown `ML-DSA-65`:

1. Set on **every voter**:

   ```bash
   OIDC_ALGORITHMS=ML-DSA-65
   ```

2. Restart the voters one after another. Users who still hold an RS256 access token get `401` and must sign in again.

With this setting, a token signed with RS256 is rejected. The order is deliberate: the token is first verified to be ML-DSA-65 (step 4), and only then is RS256 removed (step 5). Wait at least the lifetime of the old access tokens between steps 3 and 5. The lifetime is 15 min when set as recommended in [oidc.md](oidc.md); Pocket ID's default is 60 min.

## Troubleshooting

Each rejected request is logged by the voter with the line `oidc: token rejected` and the field `reason`. Check the log of the voter first.

| Symptom | Cause | Remedy |
| --- | --- | --- |
| `401`, `reason` with an audience or resource mismatch | `OIDC_AUDIENCE` or `OIDC_RESOURCE` differs from the Resource URI of the API, or a voter has the old configuration. Old sessions still have the old audience. | Set both variables to exactly the Resource URI on every voter, restart, and sign in again. |
| `401`, `reason` with an algorithm not allowed | `OIDC_ALGORITHMS` does not contain `ML-DSA-65`, or step 5 was applied while old tokens were still in use. | Add `ML-DSA-65` to `OIDC_ALGORITHMS` (see step 2) and restart. |
| Sign-in fails after the redirect from Pocket ID | The client's **Signing algorithm** was set to ML-DSA, so the ID token cannot be verified by the SPA. Or the resource is not granted to the client (step 1, Clients tab). | Set the client's **Signing algorithm** back to **Default (RS256)**. Check that the client is listed under the API's **Clients** tab with `access` ticked. |
| `403`, "the token grants no role for this application" | Role problem, not a signature problem. The `groups` scope is missing or the user is not in a mapped group. | Check that `groups` is in `OIDC_SCOPES`, that `OIDC_ROLES_SOURCE=userinfo` is set, and the group names in `OIDC_ROLE_MAP`. This is unchanged from [oidc.md](oidc.md), section 6. |
| The proxy in front of the voters rejects requests, and the voter log shows nothing | The token is about 5 KB long. The reverse proxy rejects the `Authorization` header with its default header size limit. | Raise the header buffer size in the proxy, for example `large_client_header_buffers` in nginx, and reload it. |

## Rollback

**Only the algorithm:** First set on every voter and restart, so that RS256 is accepted again:

```bash
OIDC_ALGORITHMS=RS256,ML-DSA-65
```

Then set the API's **Signing algorithm** back to **default** in Pocket ID. Keep `ML-DSA-65` in the list until the old tokens have expired, then set `OIDC_ALGORITHMS=RS256`. Sign in again if the change does not take effect.

**Remove the API entirely:** Set on every voter and the external frontend:

```bash
# remove the line OIDC_RESOURCE completely
OIDC_AUDIENCE=<client ID>
OIDC_SCOPES="openid profile email groups offline_access"
```

Remove `access` from `OIDC_SCOPES` on the voters and the external frontend, restart the voters one after another, and **every user must sign in again**. Then delete the API in Pocket ID if you no longer need it.

## Related documents

- [oidc.md](oidc.md): OIDC configuration, variables and Pocket ID setup
- [frontend.md](frontend.md): external frontend and its variables
- [cluster.md](cluster.md): rolling update of the voters
- ADR 0050: quantum-safe access tokens
