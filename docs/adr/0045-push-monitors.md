# ADR 0045: Push-Monitore (Heartbeat-Monitore)

|                 |                                                             |
|-----------------|-------------------------------------------------------------|
| **Status**      | Accepted                                                    |
| **Datum**       | 2026-12-26                                                  |
| **Entscheider** | Projektinhaber                                              |
| **Bezug**       | Z-K-02, AP-6.2, FA-CHK-01, FA-CON-01/05, FA-API-07, E3, ADR 0004, ADR 0015, ADR 0017, ADR 0018, ADR 0021, ADR 0031, ADR 0038 |

## Kontext

Bei einem Push-Monitor meldet sich das überwachte System selbst, zum Beispiel ein Cronjob nach einem Backup. Bleibt die
Meldung („Ping“) aus, gilt der Monitor als DOWN. Bisher prüfen alle Monitor-Typen aktiv ein Ziel.

Drei Eigenschaften des Clusters machen den Typ schwieriger als bei einem einzelnen Server:

- Ein Ping kommt bei **einem** Voter an, meist über einen Load Balancer. Alle Voter bewerten aber.
- Fehlende Meldungen eines Nodes zählen nie als DOWN (FA-CON-05). Beim Push-Monitor ist gerade das Fehlen das Signal.
- Ein Ausfall des Clusters darf nicht wie ein Ausfall aller Sender aussehen (vergleichbar PF-19).

Der Erwartungszeitraum kann eine Minute oder eine Woche sein. Das Prüfintervall eines Monitors taugt dafür nicht.

## Optionen

### Frage 1: Wie erfahren alle Voter von einem Ping?

**1A Ping als gewöhnlicher Heartbeat des empfangenden Voters**

- Vorteile: Kein Raft-Schreibvorgang, bestehende Replikation.
- Nachteile: Die Bewertung auf dem Leader (ADR 0021) braucht einen Sonderweg, weil hier ein einziger Node genügt und
  das Fehlen als DOWN zählt. Die Replikation ist Best Effort (FA-REP-07); ein verspäteter Ping ergibt einen
  Fehlalarm. Für die Ausfallzeit gibt es keine Heartbeats, die Uptime-Berechnung bräuchte ebenfalls einen Sonderweg.

**1B Letzter Ping je Monitor im Raft-Zustand, jeder Voter prüft ihn mit einem normalen Checker**

- Vorteile: Scheduler, Konsens, Retries, Uptime, Verlauf und Alerts bleiben unverändert. Alle Voter sehen denselben
  Stand, auch nach Neustart und Leaderwechsel.
- Nachteile: Raft-Schreibvorgänge für Pings. Muss begrenzt werden.

**1C Zusätzlicher Broadcast unter den Votern ohne Raft**

- Vorteile: Kein Raft-Log.
- Nachteile: Neues Protokoll mit eigener Konsistenz, eigenem Nachholen und eigener Persistenz.

### Frage 2: Verhalten ohne Quorum

**2A Ping mit 503 ablehnen**

- Vorteile: Einfach und ehrlich.
- Nachteile: Ein Cronjob wiederholt selten. Der Ping ist verloren und der Monitor nach der Störung fälschlich DOWN.

**2B Ping annehmen, im Speicher halten und nach Rückkehr des Quorums schreiben**

- Vorteile: Eine kurze Leaderwahl oder ein Quorumverlust kostet keinen Ping.
- Nachteile: Startet der Node vorher neu, geht der Ping verloren.

### Frage 3: Adresse und Geheimnis

**3A Token im Pfad (`/api/v1/push/<token>`)**

- Vorteile: Funktioniert mit jedem `curl`, `wget` und jedem Gerät, das nur eine URL aufrufen kann.
- Nachteile: Die URL ist das Geheimnis und kann in Proxy-Logs stehen.

**3B Token nur im Header `Authorization`**

- Vorteile: Steht nicht in Logs.
- Nachteile: Viele Geräte und einfache Skripte können das nicht.

### Frage 4: Aufbewahrung des Tokens

**4A Nur der SHA-256, Klartext einmalig nach dem Erzeugen** (wie API-Tokens, ADR 0031)

- Vorteile: Wer `state.db` oder ein Backup liest, kann keine Pings fälschen.
- Nachteile: Bei Verlust muss ein neues Token erzeugt und beim Sender eingetragen werden.

**4B Verschlüsselt gespeichert und jederzeit anzeigbar**

- Vorteile: Bequemer.
- Nachteile: Jeder mit Leserecht könnte es sehen, oder es braucht eine weitere Rechteprüfung.

## Entscheidung

Vorgeschlagen: **1B, 2B, 3A, 4A.**

**Warum 1B und nicht 1C?** Der einzige Vorteil von 1C ist der gesparte Raft-Schreibvorgang. Der ist durch die Bündelung
(Punkt 5) ohnehin auf einen Befehl je Sekunde und Voter begrenzt, gleich wie viele Pings eintreffen. Dafür müsste 1C
nachbauen, was Raft schon leistet:

- **Nachholen:** Ein Voter, der beim Ping neu startet oder getrennt ist, verpasst den Broadcast. Er hielte den Monitor
  danach für DOWN, während die anderen UP melden.
- **Persistenz:** Nach einem Neustart aller Voter wäre der letzte Ping weg. Bei einem Wochen-Cronjob fehlte er bis zu
  sieben Tage.
- **Reihenfolge und Löschen:** Veraltete Pings, ersetzte Tokens und gelöschte Monitore bräuchten eigene Regeln. In der
  FSM ergibt sich das aus der Log-Reihenfolge.

1C würde sich erst lohnen, wenn dauerhaft mehr als 500 verschiedene Monitore je Sekunde und Voter pingen.

1. **Typ `push`** als Checker-Plugin mit der Konfiguration
   - `periodSeconds`: erwarteter Abstand der Pings, 30 bis 2 678 400 (31 Tage), Standard 3600;
   - `graceSeconds`: Karenz, 0 bis 86 400, Standard 300.

   Das Intervall des Monitors legt nur fest, wie oft die Voter nachsehen.
2. **Prüfung.** Mit `letzter Ping + periodSeconds + graceSeconds` als Frist gilt:

   | Lage | Ergebnis |
   |------|----------|
   | noch nie ein Ping | kein Ergebnis, der Monitor bleibt PENDING |
   | Node kennt keinen Leader oder erst seit weniger als `min(graceSeconds, 60 s)`, mindestens 15 s | kein Ergebnis |
   | letzter Ping meldet `down` | DOWN, Fehlerklasse `assertion`, mit der Meldung des Senders |
   | Frist überschritten | DOWN, Fehlerklasse `timeout`, „no push received for …“ |
   | sonst | UP |

   „Kein Ergebnis“ ist neu: Der Checker gibt `checker.StatusNone` zurück, der Scheduler schreibt dann keinen Heartbeat.
   Nach FA-CON-05 ergibt das UNKNOWN und nie DOWN.
3. **Zuweisung.** Nur Voter kennen den Raft-Zustand. Der Typ verlangt deshalb die Capability `push-monitor`, die nur
   Voter melden. Probes bekommen solche Monitore nie. Die Capability dient zugleich als Gate für das Rolling Update
   (Mechanismus aus ADR 0042).
4. **Empfang:** `GET` und `POST /api/v1/push/{token}`, ohne Anmeldung, Query-Parameter `status` (`up` Standard, `down`)
   und `msg` (höchstens 250 Zeichen, Steuerzeichen entfernt).

   | Antwort | Bedeutung |
   |---------|-----------|
   | 204 | im Cluster gespeichert |
   | 202 | angenommen, wird nach Rückkehr des Quorums gespeichert |
   | 404 | Token unbekannt, Mandant gesperrt oder gelöscht (nicht unterscheidbar) |
   | 429 | zu viele Anfragen von dieser Adresse |

   Pausierte Monitore nehmen Pings an, damit sie nach dem Fortsetzen nicht sofort DOWN sind.
5. **Schreiben gebündelt.** Jeder Voter sammelt Pings im Speicher und behält je Monitor den neuesten. Er schreibt
   höchstens einmal je Sekunde einen Befehl `RecordPushes` mit höchstens 500 Einträgen und wartet auf ihn. Die Last
   auf Raft hängt damit nicht von der Zahl der Pings ab. Der Zeitstempel ist der des Empfangs. Die FSM übernimmt nur
   Einträge, die neuer sind als der gespeicherte, und überspringt gelöschte Monitore.
6. **Token** nach dem Schema von ADR 0031 mit eigenem Präfix `ucp_` und 256 zufälligen Bits. Gespeichert wird der SHA-256.
   `POST /api/v1/monitors/{id}/push-token` erzeugt oder ersetzt es und liefert den Klartext einmalig. Das Recht dazu
   entspricht dem Bearbeiten des Monitors. Ein neues Token macht das alte sofort ungültig. Anwendungslogs und
   Fehlermeldungen des Endpunkts enthalten den Pfad nicht.
7. **Datenmodell.** Tabelle `push_monitors` (Monitor, Mandant, Token-Hash, letzter Ping mit Status und Meldung).
   Migration `00023_push_monitors`, **Befehlsstufe 14** mit `SetPushToken` (Audit `monitor.push_token`) und
   `RecordPushes` (kein Audit). Die Zeile verschwindet mit dem Monitor und dem Mandanten. Sie geht ab Stufe 14 in den
   Fingerprint ein.
8. **Backup.** Token-Hash und letzter Ping werden exportiert, damit Sender nach einem Restore ohne Änderung weiter
   melden. Ein neuer Datensatztyp erhöht die `format_version` (ADR 0038). Beim Restore gilt der `cutoff_ms` des Backups
   nicht als Ping; Monitore mit langem Alter des letzten Pings melden DOWN, bis der Sender sich meldet.
9. **Rate-Limit** je Adresse wie für die übrigen öffentlichen Endpunkte (10/s, Spitze 50).

### Offene Fragen an den Projektinhaber

- **F1:** Reicht das einmalige Anzeigen des Tokens (Vorschlag), oder soll die URL wie bei Uptime Kuma jederzeit sichtbar
  sein (4B)?
- **F2:** Präfix `ucp_`: Die API-Tokens heißen seit vor der Umbenennung `uct_`. Beibehalten (Vorschlag) oder vor
  `v0.0.1` beide auf `pq…` umstellen?
- **F3:** Soll ein Sender auch eine Laufzeit (`ping` in ms) mitschicken können? Vorschlag: erst bei Bedarf.

## Konsequenzen

- Positiv: Cronjobs und Systeme ohne erreichbaren Port lassen sich überwachen. Bewertung, Uptime und Alerts bleiben
  unverändert. Kein Ping geht durch eine Leaderwahl verloren.
- Negativ / Risiken: Nach einem Ausfall des ganzen Clusters über eine Frist hinweg meldet ein Monitor DOWN, obwohl der
  Sender es versucht hat. Dagegen hilft nur eine Wiederholung beim Sender (`curl --retry`); die Doku nennt sie. Die
  Push-URL ist ein Geheimnis und kann in Logs eines vorgeschalteten Proxys stehen; wer sie kennt, kann Pings fälschen,
  aber nichts lesen. Abweichende Uhren der Voter verschieben die Frist um den Versatz (ADR 0020).
- Folgearbeiten:
  - Hauptagent: Token, Empfang, Rate-Limit, Rechteprüfung, FSM-Befehle.
  - Haiku-Agenten: Checker, Store und Migration, Backup-Datensatz, Angular (Push-URL mit Kopieren und Beispiel, „neues
    Token“), Doku `docs/operations/push-monitors.md`, Pflichtenheft FA-CHK-50 bis FA-CHK-53.

## Approval

| Datum      | Status   | Durch  | Anmerkung |
|------------|----------|--------|-----------|
| 2026-12-26 | Proposed | Claude | Nachtarbeit auf Anweisung des Projektinhabers; Umsetzung liegt in einem eigenen, obersten Branch des Stacks |
| 2026-12-26 | Zustimmung | Projektinhaber | im Chat: mit den Entscheidungen einschließlich 1B einverstanden; Status noch nicht gesetzt |
| 2026-12-26 | Accepted | Projektinhaber | im Chat; offene Fragen wie vorgeschlagen |
