## What and why

<!-- Briefly: what changes, why, which requirement IDs (FA-/NFA-) and ADRs -->

## Checklist

- [ ] `make lint` and `make test` green
- [ ] Large change? Then there is an accepted ADR (CLAUDE.md, Rule 2)
- [ ] Does what `Apply` does with a Raft command change (new field with effect, different validation, different result)? Then the payload has a new minimum version in `internal/cluster/versions.go` and `CommandVersion` is raised (ADR 0018)
- [ ] Schema changes only as expand (new tables, nullable columns); removing/renaming at the earliest one release later (NFA-MNT-04, ADR 0018)
- [ ] Roadmap updated
