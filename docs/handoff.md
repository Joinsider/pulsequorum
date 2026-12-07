# Handoff für den nächsten KI-Agenten

**Stand:** 2026-12-04. `origin/master` (`55bd6d8`, PR #67) enthält P0–P4, AP-6.5 (ADR 0042), die P5-ADRs 0034–0044 und AP-5.1, AP-5.2, AP-5.2c, AP-5.2b und AP-5.3. **Aktueller Branch: `feat/AP5.5a-backup-format`** (30 Commits vor `master`, nicht gepusht) mit **AP-5.5a (Backup, Export und Restore nach ADR 0038)**. Der Export-, Restore- und Messdaten-Pfad ist implementiert; offen ist der Restore-Test mit echtem Mehrknoten-Cluster. **Als Nächstes:** diesen Test schreiben und AP-5.5a abschließen, danach AP-5.5b (CA-Rotation, ADR 0039). Diese Datei ergänzt [CLAUDE.md](../CLAUDE.md) und ersetzt es nicht; bei Widerspruch gelten CLAUDE.md, das Pflichtenheft und die akzeptierten ADRs.

## 1. Zuerst lesen

1. [CLAUDE.md](../CLAUDE.md): Regeln für Delegation (Haiku 5.5), ADRs, Git und Sprache.
2. [docs/roadmap.md](roadmap.md): „Aktueller Stand“, Tabelle „P5 – Reichweite“ mit Stack-Reihenfolge und Befehlsstufen (10–13).
3. [docs/adr/README.md](adr/README.md): ADRs 0001 bis 0044 sind `Accepted`. Nächster freier ADR: **0045**. Für P5 zentral:
   - [0034](adr/0034-probe-protokoll-und-puffer.md): Probe-Protokoll, Keepalive, Failover, Puffer (AP-5.1, ✅)
   - [0035](adr/0035-private-probes-und-mandantenbindung.md): Private Probes, Mandantenbindung, Probe-Alerts (AP-5.2, ✅)
   - [0044](adr/0044-haertung-privater-probes.md): Härtung privater Probes, lokale Zielrichtlinie (AP-5.2c, ✅)
   - [0043](adr/0043-eigenes-probe-image.md): Eigenes Probe-Binary und -Image (AP-5.2b, ✅ Option A)
   - [0036](adr/0036-externes-frontend-und-client-failover.md): Externes Frontend & Client-Failover (AP-5.3, ✅)
   - [0037](adr/0037-postgresql-backend-und-lease-leader.md): PostgreSQL-Vorarbeiten (AP-5.4, ⬜ nur Vorarbeiten in P5)
   - [0038](adr/0038-backup-export-und-restore.md): Backup, Export und Restore (AP-5.5a, 🔄)
   - [0039](adr/0039-ca-rotation.md): CA-Rotation (AP-5.5b, ⬜)
   - [0040](adr/0040-ci-cd-haertung-und-manuelle-releases.md): CI/CD-Härtung und Releases (AP-5.0, 🔄)
4. [docs/betrieb/probe.md](betrieb/probe.md) und [deploy/probe/compose.yaml](../deploy/probe/compose.yaml): Probe-Betrieb (öffentlich & privat).
5. [docs/betrieb/backup.md](betrieb/backup.md): Runbook für Backup, Export und Restore (AP-5.5a).
6. [docs/pflichtenheft.md](pflichtenheft.md): insb. FA-PRB-01..10, FA-UI-02/03, FA-OBS-03 (Backup), Konfiguration (Kap. 9.5) und Risiko PF-30 (Kap. 12.1).

## 2. Stand des Projekts

| Phase | Status |
|-------|--------|
| P0 Fundament | fertig; AP-0.9/0.10 sind in AP-5.0 aufgegangen |
| P1 Kern, P2 Cluster, P3 HA-Logik | abgenommen (`docs/abnahme/p1-kern.md`, `p2-cluster.md`, `p3-ha.md`) |
| P4 Mandanten | abgenommen (`docs/abnahme/p4-mandanten.md`) |
| P5 Reichweite | AP-5.1 ✅, AP-5.2 ✅, AP-5.2c ✅, AP-5.2b ✅, AP-5.3 ✅; **AP-5.5a 🔄 (aktiv)**; AP-5.0 🔄; offen: AP-5.5b, AP-5.4 (Vorarbeiten), AP-5.6 |
| P6 Ausbau | AP-6.5 ✅ (ADR 0042); AP-6.1..6.4 offen |

**Was AP-5.1 gebracht hat:** Probe-Rolle mit `ProbeService` (`Subscribe`, `Upload`, `GetBufferStatus`), `RegisterProbe` hinter Befehlsstufe 10, Voter-Gateway `internal/probegw`, Probe-Runtime `internal/probe` mit lokalem Puffer, Failover und `ErrCertRejected`.

**Was AP-5.2 gebracht hat:** Private Probes je Mandant mit `maxPrivateProbes`, Probe-Alerts (`SetProbeAlert`, Stufe 10, `probe_offline`), Mandanten-REST-API `/api/v1/probes`, Angular-Seite `/probes` und Mandantenisolation (Tests in `internal/clusterhost/private_probe_test.go`).

**Was AP-5.2c und AP-5.2b gebracht haben:**
- AP-5.2c (ADR 0044): `internal/probepolicy`, Pflicht `PROBE_ALLOW_TARGETS` für private Probes, Typ- und Methodensperre, gehärtetes `deploy/probe/compose.yaml`. Offen: Ende-zu-Ende-Test mit Podman, da keine Container-Laufzeit verfügbar war.
- AP-5.2b (ADR 0043, Option A): `cmd/pulsequorum-probe` ohne SPA, REST, OIDC und Shoutrrr (21,7 MB, Grenze 25 MB), Architekturtest, Dockerfiles, GoReleaser-Build und Release-Workflow mit Signatur. Offen: Image-Builds und Release-Lauf nur im nächsten CI-Lauf geprüft.

**Was AP-5.3 gebracht hat:** `public_url` hinter Befehlsstufe 11, `GET /api/v1/cluster/nodes`, CORS/CSP aus `internal/publicnodes`, SPA-`NodeSelector` und `failoverInterceptor`, Auslieferung über `pulsequorum frontend` und das Image `pulsequorum-web`, E2E `make web-e2e-failover`, Doku `docs/betrieb/frontend.md`.

**Was AP-5.5a gebracht hat (Branch `feat/AP5.5a-backup-format`):**
- **`internal/backup`:** Format `age(gzip(NDJSON))` (Endung `.ucbak`), Export (`Export`, `ExportLocal`), Import/Verify (`Verify`, `Import`) und Restore (`Restorer`, `SQLiteTarget`, `BuildState`). Die Tabellenzuordnung in `tables.go` wird vom Test `TestStateTablesClassified` geprüft.
- **CLI:** `pulsequorum admin backup`, `admin restore` (mit Dry-Run ohne `--yes`) und `admin restore-metrics` (`internal/admincli/backup.go`).
- **Cluster:** RPC `RestoreBackup` (nur mit eigenem Voter-Zertifikat); Befehl `RecordBackup` auf Befehlsstufe 12 (Audit `backup.export` und `backup.restore`); Restore über `Node.RestoreState` (`raft.Restore`).
- **API & UI:** `POST /api/v1/admin/backups` (nur Plattform-Admin mit Sitzung, ein Export je Node, Audit vor dem ersten Byte) und SPA-Dialog in der Cluster-Ansicht.
- **Messdaten:** Import auf dem Leader direkt nach dem Restore; weitere Voter per `admin restore-metrics` (idempotent, Marker in `metrics.db`). Anzeige über `metrics_import_pending` in `GetStatus`.
- **Runbook:** [docs/betrieb/backup.md](betrieb/backup.md).

**Git-Stand & Arbeitshinweise:**
- `origin/master` liegt auf `55bd6d8`. Der Branch `feat/AP5.5a-backup-format` liegt 30 Commits vor `master`, ist nicht gepusht und war zu Beginn dieses Handoffs sauber bis auf eine fremde Änderung in `web/public/config.json` (nicht anfassen).
- Parallel im Repo liegen weitere Branches und Worktrees (z. B. `feat/AP5.2-*`, `feat/AP5.2c-probe-hardening`, `feat/AP5.4-*`, `ci/AP5.0-release`, `docs/adr-0043-probe-image`, `docs/adr-0044-probe-haertung`). Bestehende Worktrees anderer Branches nicht ungefragt verändern.
- **Nie pushen** und kein Force-Push, außer auf ausdrückliche Anweisung des Nutzers.

## 3. Arbeitsweise (beibehalten)

### Rollen & Delegation

- **Hauptagent:**
  - Architektur, Planung, ADRs, Roadmap, Abnahmeberichte, Code-Reviews und Commits.
  - Schreibt **sicherheitsrelevanten Code selbst**: Authentifizierung und Autorisierung (Mandantengrenze `tenant-admin` vs. `platform-admin`), Join-Token-Verwaltung mit Mandantenbindung, mTLS/PKI, Geheimnisse und Redaktion, SSRF-Durchsetzung, Protokoll- und Gateway-Prüfungen.
- **Übrige Entwicklungsarbeit an Subagenten mit Haiku 5.5** (`model: "haiku"`, Modell `claude-haiku-5-5`, gemäß CLAUDE.md Regel 1): Implementierung von Paketen, Store-Methoden, Angular-Komponenten, Tests, Lint-Fixes, Umbenennungen und Doku nach Vorgabe.
  - Prompts selbsterklärend halten: Kontext, betroffene Dateien, ADR-Bezug, Verbot von Commits und Pushes, englisches Code- und Log-Vokabular, konkreter Prüfbefehl.
  - Unabhängige Aufgaben parallel starten; Pakete, die voneinander abhängen, nacheinander.

### Review vor jedem Commit

- Diff jedes Subagenten vollständig lesen.
- Relevante Tests und Linter selbst ausführen (`go test -race ./...`, `make golangci`, bei Web `make web-test` + `make web-lint`).
- `GIT_CONFIG_GLOBAL=/dev/null make generate-check` nach jedem Commit prüfen, der `api/`, `proto/` oder SQL berührt.

### ADR-, Commit- und Sprachregeln

- **Nächster freier ADR:** **0045** (Vorlage `docs/adr/0000-template.md`, Liste `docs/adr/README.md`). Status `Accepted` setzt nur der Projektinhaber oder auf ausdrückliche Anweisung im Chat.
- **Commits:** Conventional Commits auf Englisch (`feat(...)`, `fix(...)`, `test(...)`, `docs(...)`), Body erklärt das *Warum*; logische Schritte getrennt committen. Roadmap-Status im selben Commit mitführen.
- **Sprache:** Dokumentation (Roadmap, Betriebsdoku, Handoff, ADRs) auf **Deutsch**; Code, Bezeichner, Kommentare, API-Felder, Logs und Commit-Messages auf **Englisch**.

## 4. Nächste Schritte

1. **AP-5.5a abschließen (`feat/AP5.5a-backup-format`):**
   - Restore-Test mit echtem Mehrknoten-Cluster: Follower tritt per InstallSnapshot bei, Fingerprints stimmen überein, Neustart eines Knotens. Das ist die Abnahme laut **FA-OBS-03**.
   - Danach Roadmap-Status auf ✅ setzen und im selben Commit mitführen.
2. **AP-5.5b – CA-Rotation in drei Phasen über Raft (ADR 0039, Befehlsstufe 13, FA-PKI-05):** erst nach Abschluss von AP-5.5a. Runbook mitliefern.
3. **AP-5.4 – PostgreSQL-Vorarbeiten (ADR 0037):** nur Koordinations-Schnittstelle und geteilter Apply-Kern in P5; das PostgreSQL-Backend selbst folgt nach 1.0.
4. **AP-5.0 – Release `v0.0.1`:** Repository öffentlich schalten (ADR 0040 F6, Projektinhaber), dann signierter Tag über `make release`.
5. **AP-5.6 – Abnahme AS-08 & 24-h-NAT-Langzeittest**, Release-Reife 1.0.
6. **P6 (AP-6.1..6.4)** nach Roadmap-Reihenfolge, sobald P5 abgeschlossen ist.

## 5. Offene Punkte

**Aus AP-5.5a (neu):**
- Restore-Test mit echtem Mehrknoten-Cluster fehlt (siehe Schritt 1 oben, FA-OBS-03).
- ADR 0038 verlangt, dass offene Incidents beim Restore mit einer Kennzeichnung `restored` geschlossen werden. Der Code (`internal/backup/sqlitetarget.go`, `Finish`) setzt nur `resolved_ms = MAX(started_ms, cutoff_ms)`, ohne Kennzeichnung. Entweder den Code anpassen oder ADR 0038 und Pflichtenheft nachziehen; das ist eine Abweichung vom akzeptierten ADR und braucht Entscheidung des Projektinhabers.
- Die Begrenzung auf einen Export je Node (ADR 0038, Punkt 3) gilt nur für die REST-API (`backup.ErrExportBusy` in `internal/backup/service.go`). Die CLI `admin backup` ruft `ExportLocal` direkt auf und hat keine Sperre.

**Aus AP-5.2c / AP-5.2b / AP-5.3 (aus der Roadmap):**
- Ende-zu-Ende-Test mit Podman und Start des gehärteten Compose-Beispiels (`read_only`, `cap_drop`, ICMP) stehen aus (AP-5.2c).
- Image-Builds und Release-Lauf für `pulsequorum-probe` sowie der Image-Scan sind lokal nicht ausgeführt und werden erst im nächsten CI-Lauf geprüft (AP-5.2b, AP-5.3).
- Frage an den Projektinhaber aus AP-5.3: Soll 503 „no leader“ während der Leaderwahl länger als einen Wechsel wiederholt werden? Offen außerdem O3/O5 (später).
- 24-h-NAT-Langzeittest (`FA-PRB-04`) steht für AP-5.6 aus; in `probe_test.go` ist bisher die verkürzte Simulation abgedeckt.
- Überlappendes CA-Bundle (`ca-bundle.pem`) wird bei Join, Renewal und Snapshot ausgeliefert; die dreistufige CA-Rotation selbst folgt in AP-5.5b (ADR 0039).
- `TestResolverSSRF` (`internal/checker/dnscheck/dnscheck_test.go`) kann bei parallelen `./...`-Läufen sporadisch an einem belegten lokalen Port scheitern (`address already in use`); der Einzellauf ist zuverlässig.
- Repository öffentlich schalten vor `v0.0.1` (ADR 0040 F6); Projektinhaber entscheidet.

**Aus AP-4.x (unverändert offen, sofern zutreffend):**
- **AP-4.5:** Plattform-Organisation nicht wechselbar (ADR 0032 4B); Audit-Identität bricht am Auth-Wechsel; nach Rückwechsel auf `local` gelten alte Access-Tokens bis zu 15 min; `PATCH /admin/tenants/{id}` mit `orgId` liefert bei `single` 200.
- **AP-4.4:** `POST /api-tokens` ohne Idempotency-Key; Logins/Logouts nicht im Audit-Log; Befehle vor Erreichen der alten Stufe 9 nicht im Audit-Log; kein Test mit genau 500 Batch-Operationen; STRIDE-Ergänzung für Tokens fehlt.
- **AP-4.3:** Fehlermeldungen fehlgeschlagener Checks können lokale Node-IP enthalten; 422 bei Kanälen ohne Feldzeiger; MQTT meldet bei SSRF-Sperre nur Timeout; `DeliveryError` ohne `errors.Is(..., ErrSSRFBlocked)` (Ausnahme für private Probes ist in AP-5.2 umgesetzt).
- **AP-4.2:** Ausstehende Alerts gesperrter Mandanten in Outbox; Purge-/Snapshot-Lauf im 30-s-Takt; lokaler Login meldet Sperre erst bei richtigem Passwort; fehlendes `ng lint`; i18n-Dateien unter `/i18n/` mit `max-age=3600` ohne Hash.
- **AP-4.1:** PocketID-Claim-Fixture & STRIDE-Ergänzung für OIDC fehlen; Zitadel Login V2 ignoriert `prompt=none`; `web/scripts/audit-exceptions.json` leer (CI-Security-Regeln nicht ohne Zustimmung ändern).

**Aus P3:**
- `raft_stale`-Schwellen (1000 Einträge / 10 s) vorläufig; `mixed_versions`-Karenzzeit beginnt nach Leaderwechsel neu; fehlgeschlagener Checkpoint wartet 1 h; Runbook „Fingerprint weicht ab“ fehlt; Degraded-Modus ohne UI-Anzeige.

## 6. Technische Stolpersteine

- **FSM & Befehlsstufen:** `Apply` muss strikt deterministisch sein (keine Uhr, kein Zufall, nur Befehl + Store). Aktuelle `CommandVersion` ist **`12`** (`BackupCommandLevel = 12` für `RecordBackup`, `internal/cluster/commands.go`); Stufe 10 = Probes, 11 = `public_url`, 13 = CA-Rotation (geplant). Neues Verhalten in der FSM immer mit einem Feature-Gate an die jeweilige Befehlsstufe binden, sonst divergieren gemischte Voter im Rolling Update. Jeder neue Payload-Typ braucht zwingend einen Eintrag in `internal/cluster/audit.go`, sonst schlägt `TestAuditPolicyCoversEveryPayload` fehl.
- **Backup-Tabellen:** Die Zuordnung in `internal/backup/tables.go` zwingt für jede neue Tabelle in `state.db` oder `metrics.db` eine bewusste Entscheidung (exportieren, neu verschlüsseln, neu erzeugen, neue Identität, neuer Login, flüchtig). `TestStateTablesClassified` und `TestMetricsTablesClassified` schlagen sonst fehl.
- **Restore-Marker:** Ein erfolgreicher Restore setzt `restored_from` in `fsm_meta` (`internal/backup/sqlitetarget.go`). Der Restore installiert die Datei über `Node.RestoreState` (`raft.Restore`). Ein zweiter Restore wird durch den Marker verhindert; ein Cluster ohne Marker ist frisch zu prüfen (`CheckRestorable`).
- **State-Fingerprint:** Neue Spalten/Tabellen erst ab der passenden `effectiveLevel`-Stufe in `internal/store/sqlite/state_snapshot.go` in den Fingerprint aufnehmen; siehe `fingerprint_level_test.go`.
- **Probe-Puffer & Sequenznummern:** `metrics.LastSeq` liest `MAX` über `heartbeats` **und** `stream_positions`, damit das Löschen bereits bestätigter Zeilen (`PROBE_ACK_RETAIN`) die `seq` nach einem Neustart nie auf 0 zurücksetzt. Bei Überlauf (`PROBE_BUFFER_MAX_AGE` / `PROBE_BUFFER_MAX_BYTES`) rückt `lost_below` vor, sodass der Voter Lücken sauber überspringt.
- **Probe-Zertifikatswiderruf (`ErrCertRejected`):** `internal/probe/client.go` bricht mit `ErrCertRejected` ab, sobald eine Mehrheit der bekannten Voter (`roundRejected > len(candidates)/2`) das Zertifikat ablehnt.
- **Generierter Code:** OpenAPI (`api/openapi.yaml`), Protobuf (`proto/`) und SQL (`queries/`) nie von Hand in den `gen`/`pb`/`*db`-Verzeichnissen ändern; nach Änderungen `make generate` und nach dem Commit `GIT_CONFIG_GLOBAL=/dev/null make generate-check` ausführen.
- **Sandbox & Git im Tool-Runner:**
  - In restriktiver Sandbox kann `~/.config/git/github.gitconfig` unlesbar sein und `.git/index.lock` bzw. `127.0.0.1`-TCP-Connect (`internal/api`, `internal/clusternet`, `internal/clusterhost`, `make golangci` via `go run`) blockiert werden. Nur rein lesende Sandbox-Aufrufe dürfen `GIT_CONFIG_GLOBAL=/dev/null` nutzen; `git commit`, `git rebase` usw. immer **ohne** `GIT_CONFIG_GLOBAL=/dev/null` ausführen, damit Name, E-Mail und SSH-Signatur aus `~/.config/git/github.gitconfig` greifen.
- **Test-Umgebungen & Container:** Laufende `sonarqube-mcp`-Container nicht stoppen. Web-Tests immer über `cd web && npx ng test --watch=false` (oder `make web-test`), nicht direkt mit `npx vitest`.
- **Bekannter flackernder Test (P3):** `TestDegradedModeAlertsAndCorrects` (`internal/clusterhost`) schlägt selten (~1/8 Läufen vor P5 beobachtet) mit `false_alarm` statt `confirmed` fehl (Vermutung: `last_issued_at` / `gapMinAge`-Timing in `internal/cluster/fsm.go`); vor einem Fix wäre ein ADR nötig.
