# STRIDE: Backup, Export und Restore (AP-5.5a)

| | |
|---|---|
| **Bezug** | NFA-SEC-08, FA-OBS-03, [ADR 0038](../adr/0038-backup-export-and-restore.md), Runbook [backup.md](../operations/backup.md) |
| **Stand** | 2026-12-04, Branch `feat/AP5.5a-backup-format` |
| **Umfang** | Export über API und CLI, Backup-Datei, Restore-RPC, Messdaten-Import |

## Werte und Vertrauensgrenzen

**Werte:** Fachdaten aller Mandanten, Passwort- und Token-Hashes, verschlüsselte Geheimnisse (Webhook-URLs, Monitor-Geheimnisse) samt Datenschlüsseln (DEKs), Audit-Log, Messdaten.

**Vertrauensgrenzen:**

1. Browser bzw. API-Client → REST-API (`POST /api/v1/admin/backups`).
2. Node → Backup-Datei außerhalb des Clusters (Ablage des Betreibers).
3. CLI → lokaler Node über den Cluster-Port (`RestoreBackup`, mTLS).
4. Backup-Datei → Restore (Inhalt ist bis zur Prüfung nicht vertrauenswürdig).

## Bedrohungen und Maßnahmen

| # | STRIDE | Bedrohung | Maßnahme | Rest |
|---|--------|-----------|----------|------|
| S1 | Spoofing | Ein Mandanten-Admin oder ein gestohlenes API-Token löst einen Export aus. | Nur Plattform-Admin mit Sitzung; API-Tokens (`ViaToken`) erhalten 403 (`internal/api/backups.go`). | Eine gestohlene Admin-Sitzung kann exportieren, nur an einen Empfänger, den der Angreifer kennt; das Audit-Log zeigt es. |
| S2 | Spoofing | Ein anderer Node oder eine Probe ruft `RestoreBackup` auf. | Zugriffsstufe `VoterOnly` und zusätzlich: Zertifikats-Node-ID muss die eigene sein (`internal/membership/restore.go`). Die CLI läuft auf dem Node selbst. | Wer das Voter-Zertifikat des Nodes hat, hat ohnehin den Node. |
| T1 | Tampering | Backup-Datei wird verändert oder abgeschnitten. | age authentifiziert jeden Block; Abschluss mit Mengen und SHA-256; ohne Abschluss kein Import (`internal/backup/format.go`). Der neue Zustand entsteht in einer Kopie und wird erst nach `quick_check` und Mengenprüfung installiert. | Keine. |
| T2 | Tampering | Eine gültig verschlüsselte, aber bösartig erzeugte Datei (Angreifer kennt einen Public-Key des Betreibers) schleust Daten ein. | age-Empfänger-Backups kann jeder mit dem Public-Key erzeugen. Restore braucht aber die Identität des Betreibers zum Entschlüsseln **und** läuft nur auf dem Node mit Operator-Zugang in einen frischen Cluster. Jeder Datensatz wird typisiert dekodiert; unbekannte Typen und Versionen brechen ab. | Der Betreiber muss nur eigene Dateien restoren (Runbook: Prüfsumme, Herkunft). |
| T3 | Tampering | Restore überschreibt einen produktiven Cluster. | `checkFresh` vor und nach dem Aufbau: Leader, einziger Member, keine Fachdaten, kein Marker `restored_from` (`CheckRestorable`). | Keine. |
| R1 | Repudiation | Export oder Restore bleibt unbemerkt. | `RecordBackup` (Befehlsstufe 12) mit Akteur, Empfänger-Fingerprints und Umfang; beim API-Export **vor** dem ersten Byte. CLI-Export: Eintrag nach dem Schreiben, sonst Warnung `complete but unaudited`. | Unter Stufe 12 nur Log-Eintrag; CLI-Export mit fehlgeschlagenem Audit ist möglich (bewusst, Datei bleibt). Restore mit fehlgeschlagenem Audit bleibt angewandt (Runbook). |
| I1 | Information disclosure | Backup-Datei gelangt an Dritte. | Verschlüsselung ist Pflicht, kein Klartextmodus. age X25519 oder hybrid; Passphrase nur in der CLI, mindestens 16 Zeichen, scrypt. Der Cluster kann Empfänger-Backups nicht selbst lesen. | Hashes und Metadaten sind nach Verlust der Identität für den Finder lesbar. |
| I2 | Information disclosure | DEKs oder Geheimnisse geraten in Logs oder Fehlermeldungen. | `SecretKey` verbirgt den DEK in `String`, `GoString`, `LogValue`; DEKs werden nach Gebrauch gelöscht (`Wipe`). Fehler beim Entschlüsseln und Parsen nennen weder Eingabe noch Schlüssel (`ErrDecrypt`, nur Eintragsnummer bei Empfängern). Passphrase und Identität werden nie als Argument übergeben. | Go-Speicher kann Kopien halten (GC); kein `mlock`. |
| I3 | Information disclosure | Temporäre Dateien (VACUUM-Kopie, Spool, Restore-Zustand) bleiben liegen. | Modus 0600 im `DATA_DIR`; Entfernen per `defer` und beim Start (`RemoveStaleBackupCopies`, `RemoveStaleSpools`). | Nach einem Absturz bis zum nächsten Start im `DATA_DIR`, das ohnehin `state.db` enthält. |
| I4 | Information disclosure | Der Master-Key des Quellclusters wird für den Zielcluster gebraucht und dabei verteilt. | DEKs werden ins Backup umverpackt und im Ziel mit dessen eigenem KEK gewrappt; der alte KEK verlässt den Quellcluster nie. | Keine. |
| I5 | Information disclosure | Der Download wird von Caches oder Browsern gespeichert. | `Cache-Control: no-store`, `Content-Disposition: attachment`. | Der Browser legt die Datei im Download-Ordner ab (verschlüsselt). |
| D1 | Denial of service | Viele parallele Exporte belasten Node und Platte. | Höchstens ein API-Export je Node (429, `Retry-After`); Read-Index-Wartezeit begrenzt (30 s, sonst 503). | Die CLI hat keine Sperre (nur mit Node-Zugang nutzbar). |
| D2 | Denial of service | Riesige oder endlose Restore-Streams füllen die Platte. | Spool-Grenze 8 GiB (`ResourceExhausted`), Identität höchstens 64 KiB, nur ein Restore gleichzeitig (`ErrRestoreBusy`). | Ein 8-GiB-Spool braucht freien Platz im `DATA_DIR`. |
| D3 | Denial of service | Eine Passphrase-Datei mit extremem scrypt-Faktor blockiert den Node beim Öffnen. | Work-Factor beim Entschlüsseln auf 20 begrenzt. | Keine. |
| D4 | Denial of service | Ein langer Download hält eine Lesesperre auf `metrics.db` und lässt das WAL wachsen. | Export liest eine `VACUUM INTO`-Kopie für den Zustand; Messdaten über eine eigene schreibgeschützte Verbindung. Die verlängerte Schreibfrist gilt nur für Plattform-Admins mit Sitzung. | Messdaten-Export hält die Lesesperre bis zum Ende (ADR 0013 C4, beobachten). |
| E1 | Elevation of privilege | Ein Restore hebt Rechte an (fremde Admins, Org-Bindungen) im Zielcluster. | Restore nur in einen frischen Cluster, den der Betreiber selbst aufsetzt; die Cluster-Identität (CA, Nodes, Join-Tokens) wird nicht übernommen. CLI warnt bei abweichendem `AUTH_MODE`. | Nutzer und API-Tokens des Backups sind danach gültig (beabsichtigt, ADR 0038). |
| E2 | Elevation of privilege | Über den Restore-Pfad wird ein Mandant einem anderen zugeordnet. | Datensätze werden mit ihren Mandanten-IDs unverändert übernommen; es gibt keinen Mandanten-Import in bestehende Mandanten (ADR 0038, 6B offen). | Keine. |

## Offene Punkte

- Restore-Test mit echtem Mehrknoten-Cluster (Follower-Beitritt, Fingerprints, Neustart) steht aus (Abnahme FA-OBS-03).
- CLI-Export ohne Sperre je Node: bewusst, im Runbook dokumentiert.
- Kennzeichnung `restored` an geschlossenen Incidents (ADR 0038) ist nicht umgesetzt; ohne Sicherheitsfolge.
