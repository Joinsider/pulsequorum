# Backup, Export und Restore

Dieses Runbook beschreibt, wie der Zustand eines Clusters verschlüsselt exportiert und in einen frischen Cluster zurückgespielt wird (FA-OBS-03, ADR 0038). Export geht über die Admin-Oberfläche, die REST-API und die CLI `pulsequorum admin backup`; Restore läuft nur über die CLI `pulsequorum admin restore`. Die Befehle laufen im selben Image wie der Server und lesen dieselbe Konfiguration (`DATA_DIR`, `CLUSTER_ADVERTISE`, `AUTH_MODE`, `MASTER_KEY_FILE`, …). In den Beispielen steht verkürzt `pulsequorum admin …`.

## 1. Überblick

**Was ein Backup enthält**

- Den fachlichen Zustand des Clusters aus `state.db`: Mandanten, Pläne, gelöschte Mandanten, Nutzer (mit Passwort-Hashes), Monitore mit Tags, Benachrichtigungskanäle (auch Systemkanäle), Zuordnungen Monitor–Kanal, Wartungsfenster, API-Tokens (nur Hashes), Incidents, Statushistorie und das Audit-Log.
- Die Datenschlüssel (DEKs) des Clusters. Sie werden im Export mit dem Schlüssel der Datei neu verpackt, nicht mit dem Master-Key (siehe Abschnitt 2). Geheimnisse wie Webhook-URLs bleiben als verschlüsselte Werte erhalten.
- Mit `--metrics` zusätzlich die verdichteten Messdaten aus `metrics.db`: Serien, Uptime-Rollups und Latenz-Minuten. Mit `--metrics-since` nur die Messdaten ab einem Zeitpunkt, z. B. der letzten 720 Stunden.
- Kopf (Format, Version, Backup-ID, Quellknoten, angewandter Index, Befehlsstufe, `AUTH_MODE`, Umfang und Stichtag `cutoff_ms`) und Abschluss mit Anzahl je Typ und SHA-256 über alle Zeilen.

**Was ein Backup nicht enthält**

- Die Cluster-Identität: CA, Node-Register, Inkarnationen, gesperrte Nodes und Zertifikate, Join-Tokens. Der Zielcluster behält seine eigene Identität. Zur CA siehe Abschnitt 8.
- Den Master-Key (`master.key` bzw. `MASTER_KEY_FILE`) des Quellclusters.
- Refresh-Sitzungen und Signaturschlüssel. Alle Nutzer müssen sich nach einem Restore neu anmelden.
- Flüchtige Zustände: Request-Dedup, Alert-Outbox, unbestätigte und aktive Systemalerts, Alarmzustände der Probes (`probe_alerts`) und der Monitorzustand (`monitor_states`). Monitore starten nach dem Restore in `pending`.
- Rohe Heartbeats aus `metrics.db` (`heartbeats`). Die Tabellen `minutes` und `rollups` sind nur mit `--metrics` enthalten.

**Format:** Die Datei (Endung `.ucbak`) ist `age(gzip(NDJSON))`. Die age-Hülle authentifiziert jeden Block; abgeschnittene oder manipulierte Dateien werden erkannt. Eine unverschlüsselte Ausgabe gibt es nicht.

**Verschlüsselung:** Es gibt zwei Arten von Empfängern.

- **age-Public-Keys.** Empfohlen, und zwar hybride Schlüssel mit Post-Quantum-Anteil (`age1pq1…`). Klassische X25519-Schlüssel (`age1…`) gehen weiterhin. Der Cluster kann solche Backups erzeugen, aber nicht lesen. Bis zu 16 Empfänger je Backup.
- **Passphrase** (scrypt). Nur in der CLI, nie über HTTP. Mindestens 16 Zeichen. Beim Entschlüsseln ist der scrypt-Work-Factor auf 20 begrenzt.

## 2. Schlüssel vorbereiten

Die Schlüssel erzeugt man außerhalb des Clusters mit dem Werkzeug `age-keygen` aus dem Projekt [age](https://age-encryption.org) (nicht Teil von Pulsequorum):

```bash
age-keygen -pq -o pq-backup-identity.txt   # hybrid, Post-Quantum; Datei enthält den privaten Schlüssel
age-keygen -y pq-backup-identity.txt       # gibt den Public-Key (age1pq1…) zur Identität aus
```

- **Warum hybrid:** Eine Backup-Datei lässt sich heute kopieren und später mit einem Quantencomputer entschlüsseln. Der hybride Schlüssel bleibt sicher, solange eines der beiden Verfahren hält (ADR 0048).
- **Voraussetzung:** age ab Version 1.3. Kennt `age-keygen` die Option `-pq` nicht, erst age aktualisieren. Ohne `-pq` entsteht ein klassischer X25519-Schlüssel (`age1…`).
- **Nicht mischen:** Alle Empfänger eines Backups müssen vom selben Typ sein. Hybride und klassische Schlüssel zusammen werden abgelehnt, weil der klassische den Schutz aufheben würde. Beim Wechsel alle Empfänger zusammen ersetzen. Die alten Identitäten aufheben, solange es Backups gibt, die nur sie öffnen.

- Der **Public-Key** (`age1pq1…`) geht an den Cluster, beim Export mit `--recipient` oder in die Datei für `--recipients-file` (eine Zeile je Schlüssel, `#` leitet einen Kommentar ein).
- Die **Identitätsdatei** (`AGE-SECRET-KEY-PQ-…`, klassisch `AGE-SECRET-KEY-…`) gehört offline, z. B. in einen Passwortmanager oder Tresor, **nicht** auf denselben Host und in dasselbe Volume wie `DATA_DIR`. Wer sie verliert, kann das Backup nicht mehr öffnen. Das ist beabsichtigt.
- Empfehlung: zwei Schlüssel an getrennten Orten. Jede der Identitäten öffnet die Datei; beide Public-Keys als Empfänger angeben.
- Für Skripte und Automatisierung ist eine Passphrase schlechter geeignet; sie liegt dann in einer Datei auf dem Host. Wenn eine Passphrase, dann mit `--passphrase-file` aus einer geschützten Datei.

**Der Master-Key wird für den Restore nicht gebraucht.** Die Datenschlüssel sind im Backup mit der Datei verschlüsselt, nicht mit dem Master-Key des alten Clusters. Der Zielcluster wrappt sie mit seinem eigenen Master-Key.

**Der Master-Key wird aber für den Export gebraucht.** Der Export entschlüsselt die DEKs des Quellclusters. Ist `master.key` bzw. `MASTER_KEY_FILE` nicht zugänglich, bricht die CLI mit `master key: …` ab. Deshalb den Master-Key des Clusters separat sichern (`MASTER_KEY_FILE`, siehe [compose.md](compose.md)); ohne ihn lassen sich keine neuen Backups mehr erzeugen.

## 3. Export

Export ist nur für Plattform-Administratoren mit Sitzung möglich. API-Tokens werden mit 403 abgewiesen.

### 3a. Über die Oberfläche oder die REST-API

In der Cluster-Ansicht der Admin-Oberfläche öffnet der Backup-Knopf einen Dialog: age-Public-Keys (einer pro Zeile), optional Metriken mit Zeitraum. Der Download startet nach der Erstellung automatisch.

Dasselbe über die API: `POST /api/v1/admin/backups` mit JSON:

```json
{
  "recipients": ["age1…"],
  "includeMetrics": true,
  "metricsSince": "720h"
}
```

- `metricsSince` ist eine Go-Dauer (z. B. `720h`) und nur zusammen mit `includeMetrics` erlaubt. Ohne Angabe sind alle Messdaten enthalten.
- Die Antwort ist ein Stream `application/octet-stream` mit `Content-Disposition: attachment; filename="pulsequorum-<id>.ucbak"`, `Cache-Control: no-store` und dem Header `X-Backup-Id`. Die Datei unverändert speichern.
- Der Export läuft auf dem Node, der die Anfrage erhält. Er wartet, bis dieser Node alle Einträge angewandt hat, die der Leader bei Anfrage committet hatte (Read-Index). Der Export ist also ein konsistenter Zeitpunkt.
- Vor dem ersten Byte schreibt der Cluster den Audit-Eintrag `backup.export` mit dem Benutzer als Akteur. Ist die Befehlsstufe des Clusters älter als 12, wird der Eintrag nur im Log des Nodes festgehalten (`backup export recorded locally only`).
- Über die API läuft pro Node höchstens ein Export gleichzeitig.

| Status | Bedeutung | Abhilfe |
|--------|-----------|---------|
| 401 | Keine Anmeldung | Neu anmelden. |
| 403 | API-Token oder keine Plattform-Administrator-Rolle | Mit Admin-Sitzung exportieren. |
| 422 | Ungültige Empfänger (kein `age1…`, hybride und klassische gemischt, mehr als 16), `metricsSince` ohne `includeMetrics` oder ungültige Dauer | Feldfehler in der Antwort prüfen. |
| 429 | Auf diesem Node läuft bereits ein Export; `Retry-After: 30` | Warten und wiederholen. |
| 503 | Node ist noch nicht mit dem Leader synchron; `Retry-After: 5` | Wiederholen. Bleibt es, Quorum und Netz prüfen ([cluster.md](cluster.md)). |

### 3b. Über die CLI

Die CLI läuft auf dem Node (bei Docker Compose z. B. `docker compose exec`). Der Node muss laufen und der Cluster einen Leader haben.

```bash
pulsequorum admin backup --out <datei> \
  (--recipient age1… | --recipients-file <datei> | --passphrase-file <datei> | Passphrase auf stdin) \
  [--metrics [--metrics-since <dauer>]]
```

Beispiel mit Empfängerdatei (der Pfad gilt im Container, die Datei muss dort lesbar sein), Ausgabe nach stdout und Ablage auf dem Host:

```bash
docker compose exec -T <dienst> /pulsequorum admin backup \
  --out - \
  --recipients-file /run/secrets/pq-recipients.txt \
  --metrics --metrics-since 720h \
  > /srv/backups/pq-$(date -u +%Y%m%dT%H%M%SZ).ucbak
```

- `--out` ist Pflicht. `-` schreibt auf stdout; Meldungen gehen dann nach stderr.
- Die Datei entsteht mit Modus 0600 als `<datei>.partial` und wird erst nach vollständigem Schreiben umbenannt. Bestehende Dateien werden nie überschrieben.
- Ohne Empfänger wird die Passphrase von stdin gelesen. Auf einem Terminal zweimal ohne Anzeige, sonst als eine Zeile (Pipe, Skript). Mit `--passphrase-file` aus einer Datei. Empfänger und Passphrase schließen sich aus.
- `--metrics-since` braucht `--metrics`; die Dauer ist ein Go-Wert (`720h`, `24h`).
- Am Ende nennt die CLI Backup-ID, den angewandten Index und die Anzahl je Typ. Ab Befehlsstufe 12 wird der Export im Cluster-Audit-Log als `backup.export` mit Akteur `cli:<node-id>` eingetragen; die Datei ist dann bereits geschrieben.

## 4. Aufbewahrung

- **Off-cluster ablegen.** Die verschlüsselte Datei gehört nicht auf dasselbe Volume oder denselben Host wie `DATA_DIR`. Dateiname mit Zeitstempel und Backup-ID, z. B. `pq-<zeit>-<id>.ucbak`.
- **Identität getrennt aufbewahren** (siehe Abschnitt 2). Datei und Schlüssel nie gemeinsam ablegen.
- **Regelmäßig Restore-Proben fahren.** Ein Dry-Run (ohne `--yes`) prüft nur Datei und Schlüssel; er zeigt Umfang und Mengen, stellt aber keinen Cluster wieder her. Eine echte Probe ist ein Restore in einen frischen Test-Cluster. Dessen Ergebnis mit dem Quellcluster vergleichen (Mengen je Typ, Stichtag).
- **Größe beachten.** Der Restore nimmt eine verschlüsselte Datei bis höchstens 8 GiB (8589934592 Byte) an. Größere Dateien weist der Server ab. Wachsen die Messdaten, `--metrics-since` nutzen oder ohne `--metrics` exportieren.
- **Zugriffsschutz.** Die Datei enthält Passwort- und Token-Hashes, Nutzerdaten, Monitorziele und das Audit-Log. Sie ist nicht öffentlich, auch wenn sie verschlüsselt ist.
- **Formatversion.** Ein Restore gelingt nur mit einem Binary, das mindestens so neu ist wie das des Exporteurs (`at least format version … required`). Am besten mit dem neuesten Binary restoren.

## 5. Restore

Ein Restore spielt das Backup in einen **frischen** Cluster ein. Er ist nicht für einen laufenden Cluster gedacht und lässt sich danach nicht wiederholen (der Restore-Marker verhindert es). Ein Rückweg ist nur ein neuer, leerer Cluster.

### 5.1 Voraussetzungen

Der Server prüft alle Punkte (ADR 0038, 5B, `CheckRestorable`); ist einer verletzt, bricht der Restore ab.

- Der Zielnode ist der **einzige** Member der Raft-Konfiguration und der **Leader**. Nicht-Voter zählen mit.
- Im Node-Register steht kein anderer Node.
- Die Tabellen `users`, `monitors`, `monitor_tags`, `notification_channels`, `monitor_channels`, `maintenance_windows`, `api_tokens`, `incidents`, `monitor_status_history` und `deleted_tenants` sind leer.
- Mandanten gibt es nur `default` und `_system`, Pläne nur die Standardpläne.
- In `fsm_meta` steht kein Restore-Marker `restored_from`.
- `CLUSTER_ADVERTISE` ist gesetzt. Der Node läuft.
- Im Modus `AUTH_MODE=local` muss der Restore **vor** dem Setup laufen. Der erste Administrator legt einen Nutzer an, und dann ist der Cluster nicht mehr frisch.

### 5.2 Ablauf

**1. Frischen Cluster bootstrappen.** Einen einzelnen Voter mit leerem `DATA_DIR`, gesetztem `CLUSTER_ADVERTISE` und **ohne** `CLUSTER_JOIN` starten. Er bildet einen neuen Cluster und wird Leader. Weitere Nodes noch nicht starten.

**2. Dry-Run.** Ohne `--yes` entschlüsselt und prüft die CLI die gesamte Datei und zeigt den Inhalt. Der Dry-Run verbindet sich nicht mit dem Cluster.

```bash
pulsequorum admin restore --in /srv/backups/pq-…ucbak --identity-file /run/secrets/pq-identity.txt
```

Die Ausgabe nennt Backup-ID, Erstellzeit, Quellnode, Read-Index, Befehlsstufe, `AUTH_MODE`, Umfang, Stichtag `cutoff` und die Mengen je Typ. Endet mit `dry run only; rerun with --yes to restore into this fresh cluster`.

Stimmt `AUTH_MODE` nicht mit dem Kopf überein, warnt die CLI (`the backup was made with AUTH_MODE=…`). Der Restore behält die Mandanten-Bindungen an Organisationen. Der neue Cluster muss daher mit demselben `AUTH_MODE` und Issuer laufen.

**3. Restore durchführen.** Mit `--yes`:

```bash
pulsequorum admin restore --in /srv/backups/pq-…ucbak --identity-file /run/secrets/pq-identity.txt --yes
```

Statt `--identity-file` geht auch `--passphrase-file <datei>` oder die Passphrase von stdin. Die Identität wird über den Cluster-Port an den lokalen Node gestreamt, nie als Argument übergeben und nicht protokolliert.

Der Server:

1. prüft die Voraussetzungen aus 5.1,
2. baut eine neue `state.db`: eigene Identität und eigene Befehlsstufe, Fachdaten aus dem Backup, DEKs mit dem eigenen Master-Key gewrappt, Marker `restored_from`,
3. prüft die Mengen gegen den Abschluss der Datei,
4. installiert die Datei über `raft.Restore` (Raft-Snapshot),
5. schreibt den Audit-Eintrag `backup.restore`,
6. importiert auf dem Leader die Messdaten, falls das Backup welche enthält (Abschnitt 6).

Offene Incidents werden auf den Stichtag `cutoff_ms` des Backups geschlossen und in der Oberfläche als „Beim Restore geschlossen“ gekennzeichnet (API-Feld `restored`), denn ihr tatsächliches Ende ist unbekannt. Monitore starten in `pending`. Die CLI endet mit `restored backup <id> from …` und den nächsten Schritten.

**4. Prüfen.** Anmelden als Administrator (die Passwörter stammen aus dem Backup), dann in der Node-Liste (`GET /api/v1/admin/nodes`) prüfen, dass nur dieser Node Mitglied ist. Stichproben: Mandanten, Monitore, Kanäle, Audit-Log.

**5. Weitere Voter beitreten lassen.** Die Nodes treten als **neue** Nodes mit leerem `DATA_DIR` und einem neuen Join-Token bei, wie in [cluster.md](cluster.md#voter-hinzufügen) beschrieben. Sie erhalten den Zustand über die Raft-Snapshot-Übertragung (InstallSnapshot). Nach dem Beitritt jedes Voters den Metrik-Import ausführen, wenn das Backup Messdaten enthielt.

**6. Nutzer informieren.** Alle Nutzer melden sich neu an. API-Tokens bleiben gültig, Refresh-Sitzungen gibt es nicht mehr.

## 6. Messdaten je Voter

`metrics.db` ist lokal je Node und wird nicht repliziert. Deshalb importiert jeder Voter die Messdaten selbst:

- **Leader:** importiert direkt nach dem Restore, wenn das Backup Messdaten enthält.
- **Jeder weitere Voter:** nach dem Beitritt einmal ausführen:

```bash
pulsequorum admin restore-metrics --in /srv/backups/pq-…ucbak --identity-file /run/secrets/pq-identity.txt
```

- Der Befehl braucht keine Verbindung zum Cluster und ändert nur die lokale `metrics.db`.
- Er prüft, dass die Backup-ID dem Marker `restored_from` des Clusters entspricht.
- **Idempotent:** Ein zweiter Lauf meldet `the metrics of backup <id> are already imported on this node; nothing changed` und ändert nichts. Der Marker liegt in `metrics.db`.
- Ohne Import zeigt der Node für die Zeit vor dem Restore keinen Verlauf.

**Offener Import erkennen:** `GetStatus` liefert `metrics_import_pending` (`true`, solange der Import fehlt). Die Node-Liste der API zeigt das Feld `metricsImportPending`, und die Cluster-Ansicht zeigt einen Hinweis.

## 7. Fehlerbilder

Die CLI stellt jeder Meldung `admin <befehl>: ` voran, z. B. `admin restore: verify …`. Dateipfade sind gekürzt.

| Meldung | Ursache | Abhilfe |
|---------|---------|---------|
| `this cluster is not fresh or this node is not its only member: backup: this node is not the leader` | Restore auf einem Node, der nicht Leader ist. | Restore auf dem einzigen Voter ausführen, der Leader ist. |
| `…: backup: restore needs a cluster whose only member is this node (N members, M voters)` | Im Cluster gibt es weitere Mitglieder oder Nicht-Voter. | Restore nur in einen frischen Cluster mit leerem `DATA_DIR`. Ein Cluster mit Daten wird nicht überschrieben. |
| `…: restore needs a fresh cluster: N rows in <tabelle>…` | Die Tabelle enthält Daten, z. B. Nutzer aus dem lokalen Setup. | Mit leerem `DATA_DIR` neu bootstrappen, Setup nicht vorher durchlaufen. |
| `…: restore needs a fresh cluster: fsm_meta holds the restored_from marker …` | Dieser Cluster wurde bereits restored. | Nicht erneut versuchen. Siehe Hinweis unten. |
| `…: backup: a restore is already running on this node` | Ein zweiter Restore läuft parallel. | Den laufenden abwarten, Logs prüfen. Nicht erneut starten. |
| `…: verify <datei>: backup: cannot decrypt (wrong identity or passphrase, or damaged file)` | Falscher Schlüssel oder Passphrase, oder beschädigte Datei. Die Meldung ist absichtlich allgemein. | Schlüssel bzw. Passphrase prüfen. Datei mit der Prüfsumme des Originals vergleichen (Übertragung im Binärmodus?). |
| `…: backup: invalid identity file` | Identitätsdatei ist kein gültiges age-Format. | Datei prüfen (`AGE-SECRET-KEY-…`). |
| `…: backup: truncated, trailer missing` oder `backup: checksum mismatch` | Datei unvollständig oder verändert. | Neue Kopie vom Original holen. Nicht versuchen zu reparieren. |
| `…: line 1: backup: format version too new for this binary: at least format version N required …` | Backup stammt von einem neueren Binary. | Mit dem aktuellen Binary restoren. |
| `…: restore: rpc error: code = ResourceExhausted … backup: file exceeds 8589934592 bytes` | Datei größer als 8 GiB. | Beim nächsten Export `--metrics-since` nutzen oder ohne `--metrics` exportieren. |
| `…: CLUSTER_ADVERTISE is not set` | Restore braucht die Adresse des Nodes. | `CLUSTER_ADVERTISE` setzen. |
| `…: restore: rpc error: code = Internal … backup: restored, but the metrics import failed (retry with "pulsequorum admin restore-metrics")` | Der Restore ist angewandt, nur die Messdaten nicht. | `restore-metrics` auf dem Leader mit derselben Datei und Identität ausführen. |
| `the metrics of backup <id> are already imported on this node; nothing changed` | Der Import lief schon. Keine Störung, Exit 0. | Nichts tun. |
| `this cluster was restored from backup <id> without metrics; there is nothing to import` | Backup ohne `--metrics`. | Nichts tun. Messdaten gibt es nur mit einem Backup, das sie enthält. |
| `<datei> contains no metrics` | Die übergebene Datei hat keine Messdaten. | Die Datei des Restores (mit Messdaten) angeben. |
| `…: the metrics belong to backup <a>, but this cluster was restored from <b>` | Falsche Datei für `restore-metrics`. | Die Datei mit der Backup-ID aus dem Restore angeben. |
| `this cluster was not restored from a backup; there are no restored metrics to import` | Der Cluster hat keinen Restore-Marker. | Nichts tun. Der Befehl gilt nur für restored Cluster. |
| `warning: the backup was made with AUTH_MODE=…, this node runs with AUTH_MODE=…` (Warnung, kein Abbruch) | `AUTH_MODE` weicht vom Backup ab. | `AUTH_MODE` und Issuer anpassen, bevor Nutzer sich anmelden. |
| `…: master key: …` | Export ohne lesbaren Master-Key des Quellclusters. | `MASTER_KEY_FILE` bzw. `DATA_DIR/master.key` bereitstellen. |
| `…: connect to <addr>: …` oder `…: connect to this node at <addr>: …` | Der Node läuft nicht oder `CLUSTER_ADVERTISE` stimmt nicht. | Node starten bzw. Konfiguration prüfen ([recovery.md](recovery.md)). |
| `the cluster has no leader: …` | Export oder Restore braucht einen Leader. | Quorum wiederherstellen ([recovery.md](recovery.md)). |
| `passphrase must have at least 16 characters` | Passphrase zu kurz. | Längere Passphrase wählen. |
| `the passphrases do not match` | Zweite Eingabe weicht ab. | Erneut eingeben. |
| `<datei> exists; choose another --out, backups are never overwritten` | Ziel existiert schon. | Anderen Dateinamen wählen. |
| `backup file is complete but unaudited` | Datei ist vollständig, der Audit-Eintrag fehlt. Die CLI warnt zusätzlich. | Datei behalten und prüfen. Logs und Audit-Log des Clusters ansehen. |
| `backup recorded locally only` (Warnung im Log) | Cluster-Befehlsstufe ist unter 12, der Audit-Eintrag ist also nur lokal. | Cluster auf die aktuelle Version bringen ([cluster.md](cluster.md#cluster-aktualisieren-rolling-update)). |

> **Achtung: Restore angewandt, aber Audit fehlgeschlagen.** Der Server meldet `backup: restored, but the audit entry failed`. Das bedeutet: Der Restore bleibt angewandt. Der Zustand ist bereits installiert, nur der Eintrag `backup.restore` fehlt. Ein erneuter Restore scheitert danach mit `fsm_meta holds the restored_from marker`, weil der Marker gesetzt ist. **Nicht erneut versuchen.** Stattdessen den Zustand prüfen (Mandanten, Monitore, Node-Liste) und die Logs des Leaders auf `backup restored` und den Audit-Fehler durchsehen.

## 8. Backups und CA-Rotation

- Ein Backup enthält weder die Cluster-CA noch ihren Schlüssel oder die Liste der ausgestellten Zertifikate. Ein Restore ändert deshalb nichts am Vertrauen zwischen den Nodes, auch wenn das Backup von vor einer CA-Rotation stammt.
- Anders ist es bei einer Kopie von `DATA_DIR`, etwa einem Volume-Snapshot: Sie enthält die CA mit verschlüsseltem Schlüssel und meist auch den Master-Key. Wer sie besitzt, kann Zertifikate ausstellen. Solche Kopien sind wie der Master-Key zu schützen. Ist eine abgeflossen, hilft die Notfallrotation in [ca-rotation.md](ca-rotation.md).

## 9. Verwandte Dokumente

- [recovery.md](recovery.md): Quorumverlust, Recovery-CLI, Zurücksetzen des Admin-Passworts
- [ca-rotation.md](ca-rotation.md): CA-Rotation und Notfallrotation
- [cluster.md](cluster.md): Voter hinzufügen, Node entfernen, Rolling Updates
- [compose.md](compose.md): Master-Key und Konfiguration eines Nodes
- ADR 0038: Entscheidung und Begründung (Format, Umfang, Restore-Bedingungen)
