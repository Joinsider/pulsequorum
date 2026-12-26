# CA-Rotation: Regulär und im Notfall

Dieses Runbook beschreibt, wie die Cluster-CA ohne Neustart gegen eine neue CA getauscht wird (FA-PKI-05, ADR 0039). Die Befehle laufen unter `pulsequorum admin ca`. Sie brauchen einen laufenden Node, der die Anfrage an den Leader weiterreicht. Im Compose-Betrieb wie in [recovery.md](recovery.md): `docker compose exec <dienst> /pulsequorum admin ca …`. In den Beispielen unten steht verkürzt `pulsequorum admin ca …`.

| Befehl | Wirkung |
|--------|---------|
| `admin ca status [--json]` | Phase, CAs mit Fingerprint und Ablauf, Status je Node, offene Bedingungen. Auch ohne Rotation. |
| `admin ca rotate` | Nur Vorschau. Mit `--yes` startet die Rotation (Phase 1). |
| `admin ca rotate --manual --yes` | Startet die Rotation; die Schritte `activate` und `finish` macht der Betreiber. |
| `admin ca rotate --emergency --yes` | Notfallrotation bei abgeflossenem CA-Schlüssel. |
| `admin ca rotate --algorithm ml-dsa-65\|ecdsa-p256` | Verfahren der neuen CA und aller Node-Zertifikate, Standard `ml-dsa-65`. Mit jeder Art der Rotation kombinierbar (Abschnitt 1). |
| `admin ca activate [--force]` | Phase 2: die neue CA signiert. Im Standardmodus nicht nötig. |
| `admin ca finish [--force]` | Phase 3: die alte CA wird entfernt. Im Standardmodus nicht nötig. |
| `admin ca abort` | Bricht ab und kehrt zur alten CA zurück. Keine Rückfrage. |

`--manual` und `--emergency` schließen einander aus.

## 1. Wann rotieren

- **Regulär:** Die Cluster-CA ist 10 Jahre gültig. Der Systemalert zur CA-Ablaufzeit meldet 30, 7 und 1 Tag vor dem Ablauf. Die Rotation braucht Vorlauf. Sie sollte nicht erst bei der letzten Warnung beginnen.
- **Notfall:** Der CA-Schlüssel ist abgeflossen, etwa mit einer Kopie von `DATA_DIR` (Volume-Snapshot) samt Master-Key. Dann muss die alte CA sofort das Vertrauen verlieren. Dafür gibt es `--emergency` (Abschnitt 7).

- **Verfahren wechseln:** Neue Cluster nutzen ML-DSA-65, das auch Quantencomputern standhält (ADR 0048). Ein Cluster mit ECDSA P-256 wechselt mit einer normalen Rotation. Zurück geht es mit `--algorithm ecdsa-p256`, etwa wenn in ML-DSA oder seiner Implementierung eine Schwäche bekannt wird.

**Achtung:** `rotate` ohne `--algorithm` erzeugt immer eine CA mit ML-DSA-65, auch wenn die aktive CA ECDSA nutzt. Die Vorschau und `admin ca status` nennen das Verfahren. Ältere OpenSSL-Versionen können ML-DSA-Zertifikate nicht anzeigen; `admin ca status` zeigt alles Nötige.

Die Zertifikate der Nodes (90 Tage) erneuern sich automatisch. Eine CA-Rotation ist dafür nicht nötig.

## 2. Ablauf und Dauer

Die Rotation läuft über den Raft-Zustand und wird vom Leader gesteuert. Kein Node wird neu gestartet. Die Dauer beträgt etwa 1 bis 2 Stunden. Den größten Teil macht das Warten, bis keine Verbindung mehr mit der alten CA offen sein kann (eine Stunde, siehe unten).

| Phase in `status` | Was passiert | Wartebedingung |
|-------------------|--------------|----------------|
| `1/2 trust` | Der Leader erzeugt die neue CA, Schlüssel verschlüsselt, und legt sie als `next` an. Jeder Voter nimmt sie in sein Vertrauensbündel auf (`DATA_DIR/tls/ca-bundle.pem`). Die alte CA signiert weiter. | Mindestens 2 Minuten. Danach müssen alle Voter und alle verbundenen Probes der neuen CA vertrauen. |
| `2/2 issue` | Die neue CA wird `active` und signiert ab jetzt. Die alte bleibt als `previous` vertrauenswürdig. Unbenutzte Join-Tokens werden gelöscht. Jeder Node erneuert sein Zertifikat: der Leader sofort, Follower innerhalb von 0 bis 30 Sekunden. | Alle Voter und verbundenen Probes haben ein Zertifikat der aktiven CA. Danach mindestens 1 Stunde 0 Minuten 30 Sekunden, bis alle Verbindungen der alten CA geschlossen sind. |
| (keine Rotation) | Die alte CA ist entfernt, mitsamt ihrem Schlüssel-Chiffrat. Nodes schließen Verbindungen, deren Gegenstelle ein Zertifikat der alten CA hat. | – |

- Der Leader prüft die Phasen alle 30 Sekunden. Im Notfall alle 2 Sekunden.
- Im Standardmodus schaltet der Leader die Phasen selbst weiter, sobald die Bedingungen erfüllt sind.
- Die Wartezeit nach `2/2 issue` zählt der Leader. Wechselt der Leader, beginnt sie neu. Das verlängert nur die Überlappung.

## 3. Voraussetzungen

Vor jeder Rotation prüfen:

1. **Alle Voter auf Befehlsstufe 13.** Sonst lehnt der Befehl ab: `the cluster is being updated: a CA rotation needs all voters on the new version`. Die Befehlsstufe steht nach dem Rolling Update im Cluster (siehe [cluster.md](cluster.md#cluster-aktualisieren-rolling-update)). `status` funktioniert auch vorher. Eine CA mit ML-DSA-65 braucht Befehlsstufe 15; bis dahin geht nur `--algorithm ecdsa-p256`.
2. **Alle Voter erreichbar und ein Leader vorhanden.** `status` zeigt je Voter `REACHABLE`.
3. **Keine Rotation läuft.** `status` zeigt `no rotation`.
4. **Aktuelles Backup** außerhalb des Clusters, siehe [backup.md](backup.md). Das Backup ist vor jeder Rotation Pflicht.
5. **Probes:** Alle Probes, die in der Rotation dabei sein sollen, sind online. Eine als gesund geführte Probe ohne Sitzung blockiert (Abschnitt 9).

## 4. Reguläre Rotation Schritt für Schritt

1. Zustand prüfen:

   ```bash
   pulsequorum admin ca status
   ```

2. Vorschau anzeigen. Ohne `--yes` wird nichts geändert:

   ```bash
   pulsequorum admin ca rotate
   ```

   Die Vorschau sagt, wie die Rotation abläuft, welche Nodes nicht erreichbar sind und dass offene Join-Tokens ungültig werden.

3. Starten:

   ```bash
   pulsequorum admin ca rotate --yes
   ```

   Danach gibt die CLI den Status aus.

4. Beobachten, bis `no rotation` erscheint. Das dauert etwa 1 bis 2 Stunden. Zwischendurch:

   ```bash
   pulsequorum admin ca status
   ```

Während der Rotation laufen Dienst und Checks normal weiter. Ein Leaderwechsel ist erlaubt; die Rotation läuft danach an derselben Stelle weiter.

## 5. Manuelle Rotation

Mit `--manual` wartet der Leader in jeder Phase auf einen Befehl des Betreibers. Der Ablauf:

```bash
pulsequorum admin ca rotate --manual --yes   # Phase 1 startet
pulsequorum admin ca status                  # warten, bis das Vertrauen überall da ist
pulsequorum admin ca activate                # Phase 2 startet
pulsequorum admin ca status                  # warten, bis alle Nodes erneuert sind
pulsequorum admin ca finish                  # alte CA entfernen
```

- `activate` und `finish` prüfen dieselben Bedingungen wie der Standardmodus. Sind sie nicht erfüllt, lehnt die CLI ab und nennt sie (Abschnitt 6).
- Mit `--manual` setzt der Leader eine Abbruch-Rotation trotzdem fort, siehe Abschnitt 8.

## 6. Fortschritt prüfen

```bash
pulsequorum admin ca status
pulsequorum admin ca status --json
```

Die Ausgabe enthält:

- **phase:** der Zustand der Rotation, mit Modus (`emergency`, `manual`) und Beginn der Phase.
- **CA-Tabelle:** Fingerprint, Zustand (`active`, `next`, `previous`), Verfahren und Ablaufdatum je CA.
- **Node-Tabelle:** Node-ID, Name, Rolle, `REACHABLE`, `TRUSTS NEW CA` und `CERTIFICATE FROM` (der Aussteller des Zertifikats des Nodes).
- **waiting for:** alle offenen Bedingungen, eine Zeile je Grund.

In den Logs des Leaders stehen die Meldungen `CA rotation started`, `cluster CA activated` und `cluster CA removed, CA rotation finished`. Die Erneuerung eines Nodes meldet `node certificate renewed for the active CA`.

### Was tun, wenn die Rotation nicht weiterkommt

| Meldung in `waiting for` | Bedeutung | Abhilfe |
|--------------------------|-----------|---------|
| `voter <id> is not reachable` | Der Voter antwortet nicht. Er blockiert, bis er wieder da ist oder entfernt wird. | Node starten, Netz prüfen. Kommt er nicht zurück: Entfernen mit `DELETE /api/v1/admin/nodes/{id}` (Admin-API, Plattform-Administrator). Der Node ist danach kein Mitglied mehr und blockiert nicht. |
| `voter <id> does not trust the new CA yet` | Der Voter hat die neue CA noch nicht. | Logs des Nodes prüfen. Ein Neustart ist erlaubt; der Node lädt Zustand und Vertrauensbündel aus dem Raft-Zustand. |
| `voter <id> has no certificate of the active CA yet` | Der Voter hat sein Zertifikat noch nicht erneuert. | Er erneuert innerhalb von 30 Sekunden. Bleibt es stehen, Logs des Nodes auf `renewing the node certificate for the active CA failed` prüfen. |
| `probe <id> has no session at the moment` | Eine als gesund geführte Probe ist nicht verbunden. | Probe starten, Netz prüfen. Bleibt sie weg, siehe Abschnitt 9. |
| `probe <id> does not trust the new CA yet` oder `… has no certificate of the active CA yet` | Die verbundene Probe hat den neuen Stand noch nicht übernommen. | Warten. Verbindet sich die Probe neu, holt sie den Stand. Bleibt es stehen, Probe-Logs prüfen. |
| `the new CA is only trusted until <Zeit>` | Mindestwartezeit der Phase 1. | Nichts tun. |
| `connections of the old CA may be open until <Zeit>` | Wartezeit vor dem Entfernen der alten CA. | Nichts tun. |

Fehler beim Start oder Weiterschalten:

- `the CA rotation is not ready for the next phase: …` zählt die Blocker auf. Die Zeilen oben gelten.
- `not possible at the moment, retry: …` bedeutet: kein Leader, Wechsel läuft oder Node nicht erreichbar. Nach kurzer Zeit wiederholen.
- `not possible in this phase of the CA rotation: …` bedeutet: der Befehl passt nicht zur Phase, etwa `rotate` während einer laufenden Rotation. Mit `status` prüfen.
- `CLUSTER_ADVERTISE is not set …`, `connect to this node at …` oder `no state in …`: der Node ist nicht gestartet oder falsch konfiguriert. Siehe [recovery.md](recovery.md) (Fehlerbilder).

### `--force`

`--force` bei `activate` oder `finish` übergeht alle offenen Bedingungen, auch die Wartezeiten. Der Leader protokolliert das als Warnung.

**Risiko:** Ein übergangener Node hat die neue CA nicht oder kein Zertifikat der aktiven CA. Nach `finish` wird er abgewiesen. Er muss dann neu beitreten (Abschnitt 10). Probes mit demselben Problem müssen ebenfalls neu beitreten.

### Systemalert und Metriken

- **Systemalert `ca_rotation_stalled`** (ADR 0039, Abschnitt 8): Der Leader meldet ihn, wenn eine Rotation länger als 24 Stunden in Phase 1 (`trust`), Phase 2 (`issue`) oder im Abbruch (`abort`) steht. Die Meldung nennt die Phase und die offenen Vorbedingungen, also die Nodes, die blockieren; die Abhilfe steht in der Tabelle oben. Der Alert ist keine Störung an sich, die Rotation braucht Zeit. Er zeigt, dass sie hängt. Er wird entwarnt, sobald die Rotation endet, also die alte CA entfernt ist. Die Alerts gehen an die Systemkanäle.
- **Prometheus** (ohne Mandanten-Labels, aus dem lokalen Zustand des Nodes, ohne Netzwerkaufrufe beim Scrapen):
    - `pulsequorum_ca_not_after_seconds{state}`: Ablaufzeitpunkt der CA in Unix-Sekunden, je Zustand `active`, `next` oder `previous`. Exportiert wird nur, was existiert. Nach dem Entfernen der alten CA verschwindet ihre Reihe.
    - `pulsequorum_ca_rotation_phase`: 0 keine Rotation, 1 Trust, 2 Issue. Der Abbruch zählt als 2, weil dann noch zwei CAs vertraut werden und die bisher aktive CA noch entfernt werden muss.
- Die Warnung vor dem Ablauf (`cert_expiry`, Stufen 30/7/1 Tage) bewertet nur die aktive CA. Läuft die alte oder die neue CA während der Rotation ab, folgt daraus kein Alarm.

## 7. Notfallrotation

Verwenden, wenn der CA-Schlüssel abgeflossen ist und kein Voter als kompromittiert gilt. Ist ein Voter kompromittiert, zuerst Abschnitt 7a lesen.

```bash
pulsequorum admin ca rotate --emergency          # Vorschau
pulsequorum admin ca rotate --emergency --yes
```

**Vorbedingungen** (der Start wird sonst abgelehnt):

- Alle Voter sind erreichbar.
- Das aktuelle Zertifikat jedes Voters ist erfasst. Das ist seit Befehlsstufe 13 der Fall. Nach dem Rolling Update erneuert jeder Voter sein Zertifikat einmal, damit es erfasst wird. Ist ein Zertifikat nicht erfasst, lehnt der Start ab mit `these voters would be locked out: <id> has a certificate that was not recorded`. Dann einige Minuten warten und erneut versuchen.

**Was anders ist als bei der regulären Rotation:**

- Keine Wartezeit vor der Aktivierung, keine Wartezeit vor dem Entfernen. Die CLI nennt etwa eine Minute.
- Probes blockieren nicht. Eine Probe, die der neuen CA nicht folgt, muss neu beitreten.
- Ab dem Start vertrauen die Nodes der alten CA nur noch für Zertifikate, die für den jeweiligen Node erfasst sind. Wer den alten Schlüssel hat, kann damit kein neues Zertifikat einschleusen, weil er es nicht erfassen lassen kann.
- Das Entfernen der alten CA wartet nicht eine Stunde. Die Nodes schließen die Verbindungen selbst.
- Kein Abbruch. `admin ca abort` wird abgelehnt (`an emergency rotation cannot return to the compromised CA`).
- Unbenutzte Join-Tokens sind gelöscht. Neue Tokens binden die neue CA.

**Voter fehlt:** Ein nicht erreichbarer Voter blockiert die Notfallrotation. Der Start wird mit `… is not reachable` abgelehnt. Er muss vorher mit `DELETE /api/v1/admin/nodes/{id}` entfernt werden.

### 7a. Ein Voter ist kompromittiert

Ein Angreifer mit Zugriff auf `DATA_DIR` eines Voters hat dessen KEK (Master-Key), dessen Node-Schlüssel und ein gültiges, erfasstes Zertifikat. **Eine CA-Rotation allein sperrt ihn nicht aus.** Die Reihenfolge ist deshalb:

1. **Den Node entfernen**, zuerst. Der Leader kann sich nicht selbst entfernen: vorher die Führung abgeben (siehe [cluster.md](cluster.md#node-entfernen)). Dann `DELETE /api/v1/admin/nodes/{id}`. Die Zertifikate des Nodes werden gesperrt und wirken spätestens nach 10 Sekunden. Sein `DATA_DIR` gilt als kompromittiert und wird nicht wiederverwendet.
2. **Notfallrotation** (Abschnitt 7).
3. **KEK rotieren und alle Geheimnisse ersetzen:** Kanal-URLs, OIDC-Client-Secret, JWT-Schlüssel und weitere Geheimnisse aus `state.db`. Für die KEK-Rotation gibt es im Code noch keinen Befehl (ADR 0011 nennt eine Admin-CLI als Folgearbeit). Dieser Schritt ist offen; wie er konkret geht, ist hier nicht beschrieben.
4. **Ist unklar, welcher Node betroffen ist**, reicht die Rotation nicht. Dann einen neuen Cluster aufbauen: einen frischen Voter ohne `CLUSTER_JOIN` starten, die übrigen Nodes als neue Nodes beitreten lassen (Abschnitt 10). Daten aus einem Backup nur nach Prüfung einspielen (siehe [backup.md](backup.md)). 

## 8. Abbruch

```bash
pulsequorum admin ca abort
```

Der Befehl hat keine Rückfrage.

- **Vor `activate`** (Phase `1/2 trust`): Die neue CA wird sofort entfernt. Es gibt keine Wartezeit, weil noch kein Node ein Zertifikat der neuen CA hat.
- **Nach `activate`** (Phase `2/2 issue`): Die alte CA wird wieder aktiv. Nodes, die schon ein Zertifikat der neuen CA haben, erneuern auf die alte CA. Die neue CA bleibt vertrauenswürdig, bis alle Nodes wieder die alte CA nutzen. Dann entfernt der Leader sie automatisch, ohne Wartezeit. Die Verbindungen schließen die Nodes selbst.
- **Grenzen:**
    - Im Notfallmodus nicht möglich.
    - Nach `finish` gibt es keine laufende Rotation mehr, also nichts abzubrechen. Den alten Schlüssel gibt es dann nicht mehr.
    - Ein Abbruch startet keine neue Rotation. Dafür erneut `rotate --yes` ausführen.
    - Ist nach `activate` ein Voter nicht erreichbar, bleibt die neue CA stehen, bis er zurückkommt oder entfernt wird. Die offenen Bedingungen stehen in `status`.

## 9. Probes, die offline waren

- **Probe online während der Rotation:** Sie verbindet sich neu, wenn sich der Stand ändert, und erhält das neue Vertrauensbündel und ein Zertifikat der aktiven CA.
- **Probe offline, als ungesund markiert:** Sie blockiert nicht. Kehrt sie während der Rotation zurück, kann sie den neuen Stand übernehmen. Ist sie nach `finish` noch offline, muss sie neu beitreten.
- **Probe offline und als gesund geführt:** Sie blockiert die reguläre Rotation, bis sie wieder verbunden ist. Der Status nennt sie.
- **Probe nach der Rotation:** Ein Zertifikat, das die alte CA ausstellte, wird abgewiesen. Die Probe tritt neu bei: altes `DATA_DIR` leeren, neues Join-Token erzeugen, Start mit `JOIN_TOKEN_FILE` (siehe [probe.md](probe.md)).
- Bei Notfallrotation blockieren Probes nie. Probes, die der neuen CA nicht folgen, müssen neu beitreten.

## 10. Join-Tokens und neuer Beitritt

- **Unbenutzte Join-Tokens werden bei jeder Aktivierung gelöscht**, also bei `activate` und bei einem Abbruch nach der Aktivierung. Ein Token, das vorher erzeugt wurde, funktioniert danach nicht mehr, auch wenn es noch nicht abgelaufen ist.
- **Zwischen Aktivierung und vollständiger Erneuerung** lehnt `POST /api/v1/admin/join-tokens` mit `409 Conflict` ab: `a CA rotation is in progress; retry when all voters have a certificate of the active CA`. Nach der Meldung warten und wiederholen.
- **Neue Tokens** pinnen die aktive CA. Sie werden erst ausgegeben, wenn alle Voter ein Zertifikat der aktiven CA haben (siehe oben).

**Ein Voter, der die Rotation verpasst hat** (gestoppt während der Rotation und nach `finish` zurückgekehrt) wird von den anderen Votern abgewiesen. Er tritt als neuer Node bei:

1. Den alten Eintrag entfernen: `DELETE /api/v1/admin/nodes/{id}`.
2. Sein Datenverzeichnis beiseitelegen (umbenennen, nicht löschen), dann ein leeres `DATA_DIR`.
3. Neues Join-Token erzeugen, `CLUSTER_JOIN` und `JOIN_TOKEN_FILE` setzen. Wie in [cluster.md](cluster.md#voter-hinzufügen).

## 11. Alte Snapshots und Backups

- **Raft:** `RemoveClusterCA` löscht die Zeile der alten CA mitsamt ihrem Schlüssel-Chiffrat. Ältere Raft-Snapshots und das Log bis zur Kompaktierung enthalten das Chiffrat weiterhin. Das ist dokumentiert und bei regulärer Rotation unkritisch, weil die alte CA kein Vertrauen mehr hat.
- **Backups:** `admin backup` exportiert die CA nicht (siehe [backup.md](backup.md), Abschnitt 8). Ein Restore bringt die alte CA also nicht zurück.
- **Kopien von `DATA_DIR`** von vor der Rotation enthalten die alte CA und ihr Schlüssel-Chiffrat. Nach einer Kompromittierung nicht mehr verwenden: Ein Node, der daraus startet, vertraut wieder der alten CA und wird vom Cluster abgewiesen.

## 12. Verwandte Dokumente

- [recovery.md](recovery.md): Quorumverlust, Recovery-CLI, Admin-Passwort
- [cluster.md](cluster.md): Voter hinzufügen und entfernen, Rolling Updates, Zertifikate
- [backup.md](backup.md): Backup, Restore und die Cluster-CA
- [probe.md](probe.md): Probe-Betrieb und erneuter Beitritt
- ADR 0039: Entscheidung und Begründung
- ADR 0011: Geheimnisverwaltung (KEK, DEK)

## 13. Testprotokoll

> **NICHT AUSGEFÜHRT.** Dieses Protokoll ist eine Vorlage. Es enthält keine Ergebnisse. Erst nach einem realen Lauf gegen einen Compose-Cluster ausfüllen und das Datum und die Binary-Version eintragen.

- **Datum:** …
- **Binary / Commit:** …
- **Aufbau:** Compose-Cluster mit 3 Votern, `CLUSTER_ADVERTISE` mit stabilen Namen, Befehlsstufe 13, Probe online: …
- **Lastbild:** Schreibzugriffe während der Rotation: …

| Nr. | Prüfung | Erwartet | Ergebnis |
|-----|---------|----------|----------|
| 1 | `admin ca status` ohne Rotation | `phase: no rotation` | offen |
| 2 | `admin ca rotate` ohne `--yes` | nur Vorschau, keine Änderung | offen |
| 3 | `admin ca rotate --yes` | Phase `1/2 trust`, zwei CAs | offen |
| 4 | Phase 1 → 2 nach mindestens 2 Minuten | `2/2 issue`, `activate` automatisch | offen |
| 5 | Join-Token während Phase 2 | `409 Conflict` | offen |
| 6 | Erneuerung aller Voter | alle `CERTIFICATE FROM` = neue CA, innerhalb 30 s | offen |
| 7 | Ende nach Wartezeit | `no rotation`, alte CA entfernt | offen |
| 8 | Schreibzugriffe während der Rotation | keine fehlgeschlagenen Befehle | offen |
| 9 | Leaderwechsel in Phase 2 | Rotation läuft weiter | offen |
| 10 | Altes Client-Zertifikat nach `finish` | abgewiesen | offen |
| 11 | Ungebrauchtes Token vor `activate` | nach `activate` ungültig | offen |
| 12 | `rotate --manual`, `activate`, `finish` | Schritte nur manuell | offen |
| 13 | Abbruch in Phase 1 (`abort`) | neue CA sofort entfernt | offen |
| 14 | Abbruch in Phase 2 (`abort`) | alte CA aktiv, neue CA nach Erneuerung entfernt | offen |
| 15 | Voter gestoppt, `rotate` | `… is not reachable` blockiert | offen |
| 16 | `rotate --emergency` bei gestopptem Voter | abgelehnt | offen |
| 17 | `rotate --emergency` nach Entfernen des Voters | Rotation läuft, ohne Wartezeit | offen |
| 18 | Probe folgt der Notfallrotation nicht | blockiert nicht, muss neu beitreten | offen |
| 19 | `abort` nach `--emergency` | abgelehnt | offen |
| 20 | Erneuter Beitritt eines verpassten Voters | tritt mit neuem Token bei | offen |
