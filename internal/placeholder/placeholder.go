// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

// Package placeholder replaces ${{Name}} in request bodies and webhook
// templates with secrets that are stored encrypted (ADR 0049, section D).
package placeholder

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Limits of ADR 0049.
const (
	// MaxSecrets is the number of secrets of one body or template.
	MaxSecrets = 20
	// MaxValueBytes is the size of one secret.
	MaxValueBytes = 4096
	// MaxExpandedBytes bounds the text after the replacement, because a short
	// placeholder can repeat a long secret many times.
	MaxExpandedBytes = 1 << 20

	// Pattern matches a placeholder; its only group is the name.
	Pattern = `\$\{\{[ \t]*([A-Za-z_][A-Za-z0-9_-]{0,63})[ \t]*\}\}`
)

// ErrTooLarge is returned when the text exceeds MaxExpandedBytes.
var ErrTooLarge = fmt.Errorf("the text exceeds %d bytes after the secrets are inserted", MaxExpandedBytes)

var (
	re     = regexp.MustCompile(Pattern)
	nameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]{0,63}$`)
)

// Missing returns the names used in text that have no secret, sorted.
func Missing(text string, secrets map[string]string) []string {
	var out []string
	for _, m := range re.FindAllStringSubmatch(text, -1) {
		if _, ok := secrets[m[1]]; !ok {
			out = append(out, m[1])
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// Validate checks the number, names and sizes of secrets. Errors contain names
// only, never values.
func Validate(secrets map[string]string) error {
	if len(secrets) > MaxSecrets {
		return fmt.Errorf("at most %d secrets are allowed", MaxSecrets)
	}
	names := make([]string, 0, len(secrets))
	for name := range secrets {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		switch v := secrets[name]; {
		case !nameRe.MatchString(name):
			return errors.New("a secret name must start with a letter or _ and may contain up to 64 letters, digits, _ and -")
		case v == "":
			return fmt.Errorf("secret %s is empty", name)
		case len(v) > MaxValueBytes:
			return fmt.Errorf("secret %s exceeds %d bytes", name, MaxValueBytes)
		}
	}
	return nil
}

// Expand replaces the placeholders in a single pass, so a secret that itself
// looks like a placeholder is inserted as it is. Unknown names stay unchanged.
func Expand(text string, secrets map[string]string) (string, error) {
	if len(secrets) == 0 {
		return text, nil
	}
	var b strings.Builder
	last := 0
	for _, m := range re.FindAllStringSubmatchIndex(text, -1) {
		v, ok := secrets[text[m[2]:m[3]]]
		if !ok {
			continue
		}
		if b.Len()+m[0]-last+len(v) > MaxExpandedBytes {
			return "", ErrTooLarge
		}
		b.WriteString(text[last:m[0]])
		b.WriteString(v)
		last = m[1]
	}
	if b.Len()+len(text)-last > MaxExpandedBytes {
		return "", ErrTooLarge
	}
	b.WriteString(text[last:])
	return b.String(), nil
}
