// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package cluster

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store"
	"github.com/joinsider/pulsequorum/internal/tenant"
)

// Status page rules (ADR 0046). The API reuses the exported constants and
// functions for its own checks; the FSM enforces them for every replica.
const (
	// MaxStatusPageGroups bounds the groups of one page.
	MaxStatusPageGroups = 20
	// MaxStatusPageEntries bounds the entries of one page, over all groups.
	MaxStatusPageEntries = 100
	// MaxStatusPageTitleRunes bounds the title, and also group and entry names.
	MaxStatusPageTitleRunes = 100
	// MaxStatusPageDescriptionRunes bounds the description.
	MaxStatusPageDescriptionRunes = 1000
	// MaxStatusPageTimezoneBytes bounds the IANA name of the time zone.
	MaxStatusPageTimezoneBytes = 64
)

// StatusPageDocument is the JSON document of a status page (ADR 0046). Language
// is "de" or "en". Timezone is an IANA name that the page uses for its day
// boundaries; the FSM does not load it, because replicas could differ.
type StatusPageDocument struct {
	Slug        string                  `json:"slug"`
	Title       string                  `json:"title"`
	Description string                  `json:"description"`
	Language    string                  `json:"language"`
	Timezone    string                  `json:"timezone"`
	Groups      []store.StatusPageGroup `json:"groups"`
}

// ValidStatusPageSlug reports whether s is a slug of 3 to 63 characters from
// a-z, 0-9 and '-', without a leading or trailing '-'. It is unique across all
// tenants, so it appears in public URLs.
func ValidStatusPageSlug(s string) bool {
	if len(s) < 3 || len(s) > 63 || s[0] == '-' || s[len(s)-1] == '-' {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}

// statusPageText checks a text field and returns it trimmed. The text must be
// valid UTF-8 with between minRunes and maxRunes runes, and it has no control
// characters. Newlines are allowed only if allowNewlines is set.
func statusPageText(s string, minRunes, maxRunes int, allowNewlines bool) (string, bool) {
	if !utf8.ValidString(s) {
		return "", false
	}
	t := strings.TrimSpace(s)
	if n := utf8.RuneCountInString(t); n < minRunes || n > maxRunes {
		return "", false
	}
	for _, r := range t {
		if r == '\n' && allowNewlines {
			continue
		}
		if unicode.IsControl(r) {
			return "", false
		}
	}
	return t, true
}

// statusPageFromDocument validates a status page document structurally and
// returns the record. It runs no store lookups: the monitor check and the slug
// check belong to the FSM apply. The API calls it before proposing, so both
// sides agree on the same rules.
func statusPageFromDocument(tenantID, id string, doc StatusPageDocument, issuedAt int64) (store.StatusPage, error) {
	switch {
	case tenantID == "":
		return store.StatusPage{}, invalid("status page command without tenant")
	case id == "":
		return store.StatusPage{}, invalid("status page without ID")
	case !ValidStatusPageSlug(doc.Slug):
		return store.StatusPage{}, invalid("status page slug must be 3 to 63 characters of a-z, 0-9 and '-', without a leading or trailing '-'")
	case doc.Language != "de" && doc.Language != "en":
		return store.StatusPage{}, invalid("status page language %q is not de or en", doc.Language)
	case doc.Timezone == "" || len(doc.Timezone) > MaxStatusPageTimezoneBytes:
		return store.StatusPage{}, invalid("status page timezone must be 1 to %d bytes", MaxStatusPageTimezoneBytes)
	case len(doc.Groups) > MaxStatusPageGroups:
		return store.StatusPage{}, invalid("status page has %d groups, at most %d allowed", len(doc.Groups), MaxStatusPageGroups)
	}
	title, ok := statusPageText(doc.Title, 1, MaxStatusPageTitleRunes, false)
	if !ok {
		return store.StatusPage{}, invalid("status page title must be 1 to %d characters without control characters", MaxStatusPageTitleRunes)
	}
	description, ok := statusPageText(doc.Description, 0, MaxStatusPageDescriptionRunes, true)
	if !ok {
		return store.StatusPage{}, invalid("status page description must be at most %d characters without control characters", MaxStatusPageDescriptionRunes)
	}
	groups, err := statusPageGroups(doc.Groups)
	if err != nil {
		return store.StatusPage{}, err
	}
	return store.StatusPage{
		TenantID: tenantID, ID: id, Slug: doc.Slug, Title: title, Description: description,
		Language: doc.Language, Timezone: doc.Timezone, Groups: groups,
		CreatedMs: issuedAt, UpdatedMs: issuedAt,
	}, nil
}

// statusPageGroups validates the groups and keeps the order of the document.
func statusPageGroups(in []store.StatusPageGroup) ([]store.StatusPageGroup, error) {
	groups := make([]store.StatusPageGroup, 0, len(in))
	total := 0
	for _, g := range in {
		name, ok := statusPageText(g.Name, 1, MaxStatusPageTitleRunes, false)
		if !ok {
			return nil, invalid("status page group name must be 1 to %d characters without control characters", MaxStatusPageTitleRunes)
		}
		total += len(g.Entries)
		if total > MaxStatusPageEntries {
			return nil, invalid("status page has more than %d entries", MaxStatusPageEntries)
		}
		entries, err := statusPageEntries(g.Entries)
		if err != nil {
			return nil, err
		}
		groups = append(groups, store.StatusPageGroup{Name: name, Entries: entries})
	}
	return groups, nil
}

func statusPageEntries(in []store.StatusPageEntry) ([]store.StatusPageEntry, error) {
	entries := make([]store.StatusPageEntry, 0, len(in))
	for _, e := range in {
		if e.MonitorID == "" {
			return nil, invalid("status page entry without monitor")
		}
		name, ok := statusPageText(e.Name, 1, MaxStatusPageTitleRunes, false)
		if !ok {
			return nil, invalid("status page entry name must be 1 to %d characters without control characters", MaxStatusPageTitleRunes)
		}
		entries = append(entries, store.StatusPageEntry{MonitorID: e.MonitorID, Name: name})
	}
	return entries, nil
}

// StatusPageLimitViolation returns a CodeLimitExceeded error if one more status
// page would exceed the plan limit; nil otherwise. The API calls it before
// proposing, the FSM again when applying (ADR 0029, ADR 0046).
func StatusPageLimitViolation(lim tenant.Limits, planID string, usage store.TenantUsage) error {
	if lim.MaxStatusPages != nil && usage.StatusPages >= *lim.MaxStatusPages {
		return &CommandError{Code: CodeLimitExceeded,
			Message: fmt.Sprintf("status page limit reached: plan %q allows %d status pages", planID, *lim.MaxStatusPages)}
	}
	return nil
}

// checkStatusPageLimit enforces the plan limit on creating a page. The system
// tenant has no limits. Suspension is not checked here, as for maintenance
// windows: the API refuses suspended tenants.
func checkStatusPageLimit(ctx context.Context, tx store.StateTx, tenantID string) error {
	if tenantID == store.SystemTenantID {
		return nil
	}
	tn, err := tx.GetTenant(ctx, tenantID)
	if err != nil {
		return storeError(err)
	}
	lim, err := tenantLimits(ctx, tx, tn)
	if err != nil {
		return err
	}
	usage, err := tx.TenantUsage(ctx, tenantID)
	if err != nil {
		return storeError(err)
	}
	return StatusPageLimitViolation(lim, tn.Plan, usage)
}

// checkStatusPageCommand holds the rules of every status page command: the
// command level, a tenant, and no API tokens. A status page puts tenant data on
// the internet, so only signed-in users decide about it. The API refuses tokens
// as well; the FSM repeats the rule (see actor_guard.go).
func checkStatusPageCommand(ctx context.Context, tx store.StateTx, cmd *pb.Command) error {
	if err := requireCommandLevel(ctx, tx, "status pages", StatusPageCommandLevel); err != nil {
		return err
	}
	if cmd.GetTenantId() == "" {
		return invalid("status page command without tenant")
	}
	if cmd.GetActor().GetKind() == pb.Actor_KIND_API_TOKEN {
		return invalid("API tokens cannot change status pages")
	}
	return nil
}

// StatusPageSlugTombstoneTTL is how long a deleted or renamed published status
// page slug stays reserved for its owning tenant (ADR 0049, Level 17).
const StatusPageSlugTombstoneTTL = 30 * 24 * time.Hour

// maxReservedSlugs bounds the reserved slugs of a tenant. Otherwise it could
// block any number of slugs by publishing and deleting pages.
const maxReservedSlugs = 100

// applyPutStatusPage creates or replaces a status page of the command's tenant.
// A slug used by any other page is a conflict; the message does not name the
// other tenant. Monitors of another tenant are invalid, which keeps pages
// inside the tenant boundary.
func applyPutStatusPage(ctx context.Context, tx store.StateTx, cmd *pb.Command, c *pb.PutStatusPage) (json.RawMessage, error) {
	if err := checkStatusPageCommand(ctx, tx, cmd); err != nil {
		return nil, err
	}
	tenantID := cmd.GetTenantId()
	var doc StatusPageDocument
	if err := json.Unmarshal(c.GetDocumentJson(), &doc); err != nil {
		return nil, invalid("status page document: %v", err)
	}
	now := cmd.GetIssuedAtMs()
	page, err := statusPageFromDocument(tenantID, c.GetId(), doc, now)
	if err != nil {
		return nil, err
	}
	if err := checkStatusPageMonitors(ctx, tx, tenantID, page); err != nil {
		return nil, err
	}
	level, err := currentCommandLevel(ctx, tx)
	if err != nil {
		return nil, err
	}
	if err := checkStatusPageSlugAvailable(ctx, tx, tenantID, page.ID, page.Slug, level, now); err != nil {
		return nil, err
	}
	oldPage, err := loadExistingStatusPage(ctx, tx, tenantID, c.GetId(), c.GetExpectedRevision(), level)
	if err != nil {
		return nil, err
	}
	if err := tx.PutStatusPage(ctx, page, c.GetExpectedRevision()); err != nil {
		return nil, storeError(err)
	}
	if oldPage != nil && oldPage.Published && oldPage.Slug != page.Slug {
		if err := reserveSlug(ctx, tx, oldPage.Slug, tenantID, now); err != nil {
			return nil, err
		}
	}
	return json.Marshal(PutResult{ID: c.GetId(), Revision: c.GetExpectedRevision() + 1})
}

func checkStatusPageMonitors(ctx context.Context, tx store.StateTx, tenantID string, page store.StatusPage) error {
	for _, g := range page.Groups {
		for _, e := range g.Entries {
			_, err := tx.GetMonitor(ctx, tenantID, e.MonitorID)
			if errors.Is(err, store.ErrNotFound) {
				return invalid("monitor %s is not part of the tenant", e.MonitorID)
			}
			if err != nil {
				return storeError(err)
			}
		}
	}
	return nil
}

func checkStatusPageSlugAvailable(ctx context.Context, tx store.StateTx, tenantID, pageID, slug string, level uint32, now int64) error {
	other, err := tx.GetStatusPageBySlug(ctx, slug)
	if err == nil && (other.TenantID != tenantID || other.ID != pageID) {
		return storeError(fmt.Errorf("status page slug is already in use: %w", store.ErrConflict))
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return storeError(err)
	}
	if level < HardeningCommandLevel {
		return nil
	}
	if err := tx.PruneStatusPageSlugTombstones(ctx, now); err != nil {
		return storeError(err)
	}
	tb, tbErr := tx.GetStatusPageSlugTombstone(ctx, slug)
	// The tombstone stays when its owner uses the slug again: the page can
	// be deleted unpublished, and old links still point to the slug then.
	if tbErr == nil && tb.ExpiresMs > now && tb.OwnerTenantID != tenantID {
		return storeError(fmt.Errorf("status page slug is already in use: %w", store.ErrConflict))
	}
	if tbErr != nil && !errors.Is(tbErr, store.ErrNotFound) {
		return storeError(tbErr)
	}
	return nil
}

func loadExistingStatusPage(ctx context.Context, tx store.StateTx, tenantID, id string, expectedRev uint64, level uint32) (*store.StatusPage, error) {
	if expectedRev == 0 {
		return nil, checkStatusPageLimit(ctx, tx, tenantID)
	}
	if level < HardeningCommandLevel {
		return nil, nil
	}
	existing, err := tx.GetStatusPage(ctx, tenantID, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, storeError(err)
	}
	return &existing, nil
}

// reserveSlug keeps the slug of a page that was public for its tenant, so that
// no other tenant can take over links that are still in use (ADR 0049).
func reserveSlug(ctx context.Context, tx store.StateTx, slug, tenantID string, now int64) error {
	err := tx.PutStatusPageSlugTombstone(ctx, store.StatusPageSlugTombstone{
		Slug: slug, OwnerTenantID: tenantID, DeletedMs: now, ExpiresMs: now + StatusPageSlugTombstoneTTL.Milliseconds(),
	})
	if err != nil {
		return storeError(err)
	}
	if err := tx.TrimStatusPageSlugTombstones(ctx, tenantID, maxReservedSlugs); err != nil {
		return storeError(err)
	}
	return nil
}

// reserveWithdrawnSlug reserves the slug when a public page is withdrawn.
// Otherwise a page that is withdrawn before it is deleted leaves its slug free.
func reserveWithdrawnSlug(ctx context.Context, tx store.StateTx, cmd *pb.Command, id string) error {
	level, err := currentCommandLevel(ctx, tx)
	if err != nil {
		return err
	}
	if level < HardeningCommandLevel {
		return nil
	}
	page, err := tx.GetStatusPage(ctx, cmd.GetTenantId(), id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return nil // the update reports it
	case err != nil:
		return storeError(err)
	case !page.Published:
		return nil
	}
	return reserveSlug(ctx, tx, page.Slug, cmd.GetTenantId(), cmd.GetIssuedAtMs())
}

// applySetStatusPagePublished publishes or unpublishes a page. The document is
// kept and the revision advances.
func applySetStatusPagePublished(ctx context.Context, tx store.StateTx, cmd *pb.Command, c *pb.SetStatusPagePublished) (json.RawMessage, error) {
	if err := checkStatusPageCommand(ctx, tx, cmd); err != nil {
		return nil, err
	}
	if c.GetId() == "" {
		return nil, invalid("status page without ID")
	}
	if !c.GetPublished() {
		if err := reserveWithdrawnSlug(ctx, tx, cmd, c.GetId()); err != nil {
			return nil, err
		}
	}
	if err := tx.SetStatusPagePublished(ctx, cmd.GetTenantId(), c.GetId(), c.GetPublished(), cmd.GetIssuedAtMs(), c.GetExpectedRevision()); err != nil {
		return nil, storeError(err)
	}
	return json.Marshal(PutResult{ID: c.GetId(), Revision: c.GetExpectedRevision() + 1})
}

// applyDeleteStatusPage deletes a page of the command's tenant.
func applyDeleteStatusPage(ctx context.Context, tx store.StateTx, cmd *pb.Command, c *pb.DeleteStatusPage) (json.RawMessage, error) {
	if err := checkStatusPageCommand(ctx, tx, cmd); err != nil {
		return nil, err
	}
	level, err := currentCommandLevel(ctx, tx)
	if err != nil {
		return nil, err
	}
	var oldPage *store.StatusPage
	if level >= HardeningCommandLevel {
		existing, err := tx.GetStatusPage(ctx, cmd.GetTenantId(), c.GetId())
		if err == nil {
			oldPage = &existing
		} else if !errors.Is(err, store.ErrNotFound) {
			return nil, storeError(err)
		}
	}
	if err := tx.DeleteStatusPage(ctx, cmd.GetTenantId(), c.GetId()); err != nil {
		return nil, storeError(err)
	}
	if oldPage != nil && oldPage.Published {
		if err := reserveSlug(ctx, tx, oldPage.Slug, cmd.GetTenantId(), cmd.GetIssuedAtMs()); err != nil {
			return nil, err
		}
	}
	return json.Marshal(PutResult{ID: c.GetId()})
}

// NewPutStatusPage builds the command that creates (expectedRevision 0) or
// replaces a status page. It returns an ErrInvalidCommand error for a document
// the FSM would reject, so such a command never reaches the log.
func NewPutStatusPage(requestID, tenantID, id string, doc StatusPageDocument, expectedRevision uint64) (*pb.Command, error) {
	if _, err := statusPageFromDocument(tenantID, id, doc, 0); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("encode status page %s: %w", id, err)
	}
	return stamp(&pb.Command{
		RequestId: requestID,
		TenantId:  tenantID,
		Payload: &pb.Command_PutStatusPage{PutStatusPage: &pb.PutStatusPage{
			Id: id, ExpectedRevision: expectedRevision, DocumentJson: raw,
		}},
	}), nil
}

// NewSetStatusPagePublished builds the command that publishes or unpublishes a
// status page at expectedRevision.
func NewSetStatusPagePublished(requestID, tenantID, id string, published bool, expectedRevision uint64) *pb.Command {
	return stamp(&pb.Command{
		RequestId: requestID,
		TenantId:  tenantID,
		Payload: &pb.Command_SetStatusPagePublished{SetStatusPagePublished: &pb.SetStatusPagePublished{
			Id: id, ExpectedRevision: expectedRevision, Published: published,
		}},
	})
}

// NewDeleteStatusPage builds the command that deletes a status page.
func NewDeleteStatusPage(requestID, tenantID, id string) *pb.Command {
	return stamp(&pb.Command{
		RequestId: requestID,
		TenantId:  tenantID,
		Payload:   &pb.Command_DeleteStatusPage{DeleteStatusPage: &pb.DeleteStatusPage{Id: id}},
	})
}
