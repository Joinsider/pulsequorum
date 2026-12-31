// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package alert

import (
	"net/url"
	"slices"
	"strings"
)

// Query parameters shown unmasked: they name recipients, not credentials.
var publicParams = []string{"chats", "channel", "channels", "to", "from", "fromaddress", "toaddresses", "title", "priority", "tags", "devices", "events", "rooms", "port"}

// isPublicHostScheme reports whether the URL host names a server rather than
// holding a credential or API key (non-urlHostServices Shoutrrr schemes).
func isPublicHostScheme(rawScheme string) bool {
	scheme, _, _ := strings.Cut(strings.ToLower(rawScheme), "+")
	return scheme == "http" || scheme == "https" || urlHostServices[scheme]
}

// Mask replaces secrets in display, logs and API responses; in an update
// it means "keep the stored value".
const Mask = "***"

// MaskURL hides credentials of a channel URL for display and logs (FA-ALR-09):
// user info and path become *** and query values are masked unless they are
// known to be harmless. Unparsable input is masked completely.
func MaskURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" {
		return Mask
	}
	out := u.Scheme + "://"
	if u.User != nil {
		out += Mask + "@"
	}
	if u.Host != "" {
		out += maskedHost(u.Scheme, u.Host)
	}
	if strings.Trim(u.Path, "/") != "" || u.Opaque != "" {
		out += "/" + Mask
	}
	if len(u.RawQuery) > 0 {
		out += "?" + maskQuery(u.Query())
	}
	return out
}

func maskedHost(scheme, host string) string {
	if isPublicHostScheme(scheme) {
		return host
	}
	return Mask
}

func maskQuery(q url.Values) string {
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		v := Mask
		if slices.Contains(publicParams, strings.ToLower(k)) {
			v = q.Get(k)
		}
		parts = append(parts, k+"="+v)
	}
	return strings.Join(parts, "&")
}

// secretParts returns the parts of a URL that may be credentials: the whole
// URL, user name, password, path segments and query values. Redact skips
// short parts to keep messages readable.
func secretParts(raw string) []string {
	parts := []string{raw}
	u, err := url.Parse(raw)
	if err != nil {
		return parts
	}
	if u.User != nil {
		parts = append(parts, u.User.Username())
		if p, ok := u.User.Password(); ok {
			parts = append(parts, p)
		}
	}
	if u.Host != "" && !isPublicHostScheme(u.Scheme) {
		parts = append(parts, u.Host, u.Hostname())
	}
	parts = append(parts, strings.Split(u.Path, "/")...)
	for _, vs := range u.Query() {
		parts = append(parts, vs...)
	}
	parts = append(parts, u.Opaque, u.RawQuery)
	return parts
}

// Redact removes every secret (at least 4 characters long) and its URL-escaped
// form from msg, longest first.
func Redact(msg string, secrets ...string) string {
	var all []string
	for _, s := range secrets {
		if len(s) >= 4 {
			all = append(all, s, url.QueryEscape(s), url.PathEscape(s))
		}
	}
	slices.SortFunc(all, func(a, b string) int { return len(b) - len(a) })
	for _, s := range all {
		msg = strings.ReplaceAll(msg, s, Mask)
	}
	return msg
}
