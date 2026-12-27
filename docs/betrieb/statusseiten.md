# Öffentliche Statusseiten

Grundlage ist [ADR 0046](../adr/0046-oeffentliche-statusseiten.md) (FA-STP-01). Eine Statusseite zeigt ohne Anmeldung, wie es ausgewählten Monitoren eines Mandanten geht. Statusseiten gibt es erst, wenn alle Voter Befehlsstufe 16 können und der Cluster diese Stufe erreicht hat.

## 1. Anlegen und veröffentlichen

Unter **Statusseiten** legst du Titel, Adresse (Slug), Beschreibung, Sprache und Zeitzone fest. Danach fügst du Gruppen hinzu und in jeder Gruppe Monitore mit einem **öffentlichen Namen**. Eine neue Seite ist ein Entwurf und nicht erreichbar.

| Aktion | Rolle |
|--------|-------|
| Ansehen | alle Rollen des Mandanten |
| Anlegen, ändern, löschen | `tenant-editor`, `tenant-admin` |
| Veröffentlichen, zurückziehen | `tenant-admin` |

- Ein `tenant-editor` darf auch eine **bereits veröffentlichte** Seite ändern. Die Änderung ist innerhalb von 30 Sekunden öffentlich.
- API-Tokens haben keinen Zugriff auf die Verwaltung der Statusseiten.
- Alle Änderungen stehen im Audit-Log.
- Der Slug ist im ganzen Cluster eindeutig. Ist er vergeben, auch durch einen anderen Mandanten, antwortet der Server mit 409.
- Grenzen: 20 Gruppen und 100 Einträge je Seite. Die Zahl der Seiten begrenzt der Plan des Mandanten.

## 2. Was öffentlich ist

Öffentlich sind Titel, Beschreibung, Gruppen, die öffentlichen Namen, der Zustand und sein Beginn, die Uptime für 24 Stunden, 7 und 30 Tage, ein Balken je Tag für 90 Tage sowie Beginn und Ende von Vorfällen.

Nie öffentlich sind der interne Name des Monitors, Ziel, Typ, Fehlermeldung, Node-Namen, IDs und der Mandant.

Ein Entwurf, eine unbekannte Adresse und die Seite eines gesperrten Mandanten liefern dieselbe 404-Antwort.

## 3. Adressen

| Adresse | Inhalt |
|---------|--------|
| `/status/<slug>` | fertige HTML-Seite ohne JavaScript, lädt sich jede Minute neu |
| `/api/v1/public/status/<slug>` | dieselben Angaben als JSON |

Jeder Voter liefert beide Adressen aus, auch ohne Quorum. Ist sein Stand veraltet, steht ein Hinweis auf der Seite.

## 4. Reverse Proxy

- Der Proxy muss `/status/` und `/api/v1/public/status/` an die Voter weiterleiten. Leitet er wie im Beispiel in [compose.md](compose.md) alles weiter, ist nichts zu tun.
- Ein **externer Frontend-Host** ([frontend.md](frontend.md)) liefert keine Statusseiten aus. Die öffentliche Adresse gehört immer zu einem Voter.
- Soll die Seite den Ausfall eines Voters überstehen, muss der Proxy oder das DNS auf einen anderen Voter ausweichen. Fällt der ganze Cluster aus, ist auch die Statusseite weg.
- Eine eigene Domain je Seite gibt es noch nicht (zweite Stufe im ADR).

## 5. Last und Zwischenspeicher

- Jeder Voter hält eine Seite 30 Sekunden im Speicher und schickt `Cache-Control: public, max-age=30`. Ein CDN oder Proxy darf sie so lange zwischenspeichern.
- Zurückziehen, Löschen und das Sperren des Mandanten wirken am Voter sofort. Ein Zwischenspeicher davor und der Browser können die Seite noch bis zu 30 Sekunden zeigen.
- Ein gelöschter Monitor kann bis zu 30 Sekunden sichtbar bleiben.
- Je Client-IP sind 100 Anfragen pro Sekunde erlaubt, kurzzeitig 500. Hinter einem Reverse Proxy sieht der Voter nur dessen Adresse. **Alle Besucher teilen sich dann diese Grenze.** Bei vielen Besuchern sollte der Proxy die Seite 30 Sekunden zwischenspeichern.
