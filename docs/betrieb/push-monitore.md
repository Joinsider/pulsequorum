# Push-Monitore

Bei einem Push-Monitor meldet sich das überwachte System selbst, zum Beispiel ein Cronjob nach einem Backup. Bleibt die Meldung („Ping“) aus, geht der Monitor auf DOWN (ADR 0045).

## Einrichten

1. Monitor vom Typ „Push“ anlegen:
   - **Erwartetes Intervall:** längste Zeit zwischen zwei Pings, 30 Sekunden bis 31 Tage. Für einen täglichen Job 86400.
   - **Karenzzeit:** Zusatzzeit, bevor das Ausbleiben zählt. Sie sollte Laufzeit und Schwankungen des Jobs abdecken.
   - Das **Prüfintervall** legt nur fest, wie oft der Cluster nachsieht.
2. Auf der Detailseite „Push-URL erstellen“ wählen und die URL kopieren. Sie wird nur einmal angezeigt.
3. Den Aufruf ans Ende des Jobs setzen.

Bis zum ersten Ping bleibt der Monitor auf PENDING und löst keinen Alert aus.

## Senden

```bash
backup.sh && curl -fsS --retry 3 "https://pulsequorum.example.com/api/v1/push/<token>"
```

`GET` und `POST` sind gleichwertig. Optionale Parameter:

| Parameter | Bedeutung |
|-----------|-----------|
| `status` | `up` (Standard) oder `down`, um einen Fehler sofort zu melden |
| `msg` | kurze Meldung, höchstens 250 Zeichen |

Erfolg und Fehler melden:

```bash
if backup.sh; then status=up; else status=down; fi
curl -fsS --retry 3 "https://pulsequorum.example.com/api/v1/push/<token>?status=$status"
```

| Antwort | Bedeutung |
|---------|-----------|
| 204 | gespeichert |
| 202 | angenommen; wird gespeichert, sobald der Cluster wieder ein Quorum hat |
| 400 | `status` ist weder `up` noch `down` |
| 404 | Token unbekannt oder ersetzt, Monitor gelöscht oder Mandant gesperrt |
| 429 | zu viele Aufrufe von dieser Adresse |

## Sicherheit

- Die URL ist ein Geheimnis. Wer sie kennt, kann Pings für diesen Monitor senden, aber nichts lesen.
- Pulsequorum speichert nur den Hash des Tokens und schreibt die URL nicht in seine Logs. Ein vorgeschalteter Reverse-Proxy protokolliert den Pfad `/api/v1/push/…` in der Regel; das Zugriffslog dort ausnehmen oder kürzen.
- Ist die URL bekannt geworden: „Push-URL ersetzen“. Die alte funktioniert sofort nicht mehr.

## Verhalten bei Störungen des Clusters

- **Leaderwahl oder kurzer Quorumverlust:** Der angesprochene Voter merkt sich den Ping und antwortet mit 202. Startet dieser Voter vor der Rückkehr des Quorums neu, geht der Ping verloren.
- **Voter ohne Leader** bewerten Push-Monitore nicht und melden deshalb kein DOWN.
- **Der ganze Cluster ist nicht erreichbar:** Pings in dieser Zeit fehlen. Läuft die Frist währenddessen ab, geht der Monitor danach auf DOWN, bis der nächste Ping kommt. `--retry` überbrückt kurze Ausfälle.
- **Nach einem Restore** gelten Token und letzter Ping aus dem Backup.

## Probes und Rolling Update

Push-Monitore laufen nur auf Votern. Eine Zuweisung an Probes hat keine Wirkung. Anlegen lassen sie sich erst, wenn alle Voter auf einer Version mit Befehlsstufe 14 laufen.
