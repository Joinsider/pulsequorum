# Secrets in request bodies and webhook templates

A password or API key in the body of an HTTP monitor or in a webhook template should not be written there directly: everyone who may read the monitor or the channel would see it. Write a placeholder instead and store the value as a secret (FA-CHK-17, FA-ALR-07, ADR 0049).

```json
{"user": "monitoring", "password": "${{ApiPassword}}"}
```

- **HTTP monitor:** the placeholder is in `config.body`, the value in `config.bodySecrets`, for example `{"ApiPassword": "…"}`.
- **Webhook channel:** the placeholder is in `webhook.bodyTemplate`, the value in `webhook.templateSecrets`.

In the web UI, a field for the value appears below the body as soon as it contains a placeholder.

## Rules

- A name starts with a letter or `_` and has up to 64 letters, digits, `_` and `-`. Upper and lower case differ.
- At most 20 secrets with up to 4096 bytes each. After the replacement, the body of a monitor may have at most 1 MiB.
- In webhook templates, `{{variable}}` and `${{Name}}` can be mixed. The value is inserted JSON-encoded. In the body of a monitor, the value is inserted exactly as it is, because the body may have any format: a value with `"` or `\` breaks a JSON body unless it is entered in escaped form.
- The replacement runs once. A value that itself contains `${{…}}` or `{{…}}` is not replaced again.
- If a monitor has no secrets at all, `${{…}}` in the body is ordinary text. As soon as it has one, every placeholder needs a value.

## Security

- Values are stored encrypted (ADR 0011, ADR 0015). The API and the web UI show `***`.
- Saving `***` keeps the stored value, but only while scheme, host and port of the URL stay the same. After a change of the destination, the values must be entered again. An entry that is left out is deleted.
- If the target of a monitor with body secrets redirects to another origin or from `https` to `http`, the check fails and nothing is sent there. Webhooks never follow such redirects.
- Values are removed from check messages and delivery errors, also if the target sends them back. This works for values with at least 4 characters that are returned unchanged. A target that returns a value in another form, for example Base64, can still make it visible.

## Rolling update

Webhook template secrets need command level 17. Monitors with `bodySecrets` are accepted once every voter reports the capability `http-body-secrets`; until then the API responds with 422 and names the voters that still need to be updated. Older probes report such monitors as a configuration error (error class `internal`) until they are updated.
