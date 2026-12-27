# ADR 0046: Öffentliche Statusseiten pro Mandant

|                 |                                                             |
|-----------------|-------------------------------------------------------------|
| **Status**      | Accepted                                                    |
| **Datum**       | 2026-12-26                                                  |
| **Entscheider** | Projektinhaber                                              |
| **Bezug**       | FA-STP-01, FA-TEN-04, Z-K-01, E14, AP-6.1, ADR 0012, ADR 0018, ADR 0029, ADR 0036, ADR 0038 |

## Kontext

Ein Mandant soll seinen Kunden den Zustand ausgewählter Dienste zeigen können, ohne Anmeldung. FA-STP-01 nennt
Monitore, Gruppen, Incidents und eine eigene Domain. Das Limit „Statusseiten“ steht schon in den Plänen (FA-TEN-04).

Statusseiten sind der erste Weg, auf dem Daten eines Mandanten **ohne Anmeldung** herausgehen. Heute sind nur Zustand
des Nodes und Knotenliste öffentlich. Monitor-Konfigurationen enthalten Ziele, interne Hostnamen und Fehlermeldungen,
die nicht nach außen gehören. Außerdem steigt die Last genau dann, wenn etwas ausgefallen ist.

## Optionen

### Frage 1: Was wird veröffentlicht?

**1A Monitor-Daten mit ausgeblendeten Feldern**

- Vorteile: Wenig neuer Code.
- Nachteile: Jedes neue Feld ist zunächst öffentlich. Ein vergessenes Feld ist ein Datenleck.

**1B Eigene öffentliche Typen, nur ausdrücklich eingetragene Angaben**

- Vorteile: Nichts wird versehentlich öffentlich. Der Mandant vergibt je Eintrag einen öffentlichen Namen.
- Nachteile: Eigener Vertrag und eigene Abbildung.

### Frage 2: Auslieferung

**2A Route in der bestehenden SPA (`/status/<slug>`)**

- Vorteile: Ein Build, vorhandene Übersetzungen und Komponenten.
- Nachteile: Lädt die Hülle der Verwaltungsoberfläche; ohne JavaScript bleibt die Seite leer.

**2B Vom Backend gerendertes HTML ohne JavaScript (`html/template`)**

- Vorteile: Klein, schnell, gut zwischenzuspeichern, strenge CSP (`script-src 'none'`), lesbar für Suchmaschinen und
  Screenreader.
- Nachteile: Zweite Darstellungstechnik neben Angular, Übersetzungen im Go-Code.

### Frage 3: Eigene Domain

**3A Nicht in der ersten Stufe**

- Vorteile: Keine Zertifikats- und Besitzprüfung nötig.
- Nachteile: Die Seite liegt unter der Domain der Plattform.

**3B Zuordnung über den `Host`-Header, TLS am Reverse-Proxy des Betreibers**

- Vorteile: Eigene Domain ohne ACME im Produkt.
- Nachteile: Ohne Nachweis des Besitzes kann ein Mandant die Domain eines anderen eintragen.

**3C Wie 3B mit Nachweis per DNS-TXT-Eintrag**

- Vorteile: Verhindert fremde Domains.
- Nachteile: Zusätzlicher Ablauf und wiederkehrende Prüfung.

## Entscheidung

Vorgeschlagen: **1B, 2B, 3A**, danach 3C als zweite Stufe.

**Was bringt 2B?** Der wichtigste Vorteil zeigt sich bei einer Störung: Viele Besucher rufen die Seite gleichzeitig auf,
oft mobil und mit schlechter Verbindung. 2B liefert dann eine einzige fertige, kurz zwischenspeicherbare Antwort. 2A
liefert erst die Hülle der Anwendung, danach Skripte, danach die Daten. Fällt einer der Schritte aus, bleibt die Seite
leer. Dazu kommt die Sicherheit: Die einzige Seite ohne Anmeldung führt keine Skripte aus und teilt keinen Code mit der
Verwaltungsoberfläche. Der Preis ist eine zweite, kleine Vorlage mit eigenen Übersetzungen.

**Wie machen es andere?** Geprüft am 2026-12-26 am ausgelieferten HTML je einer öffentlichen Seite, ohne JavaScript
auszuführen:

| Produkt | Zustand schon im HTML? |
|---------|------------------------|
| Atlassian Statuspage (githubstatus.com) | ja |
| Better Stack | ja |
| Instatus | ja |
| cState | ja |
| Uptime Kuma | nein, leere Seite; die Daten liegen als Skript bei und werden im Browser gerendert |
| Gatus | nein, „Enable JavaScript to view this page“ |

Alle sechs laden zusätzlich Skripte für Bedienelemente. Die auf Statusseiten spezialisierten Dienste liefern den Inhalt
also fertig aus, die selbst gehosteten Monitore mit eingebauter Statusseite nutzen ihre Browser-Anwendung mit. 2B folgt
der ersten Gruppe. Ganz ohne Skripte ist strenger als alle geprüften Seiten. Reicht das später nicht, kann ein kleines
Skript dazukommen, ohne die Entscheidung umzuwerfen.

1. **Modell.** Eine Statusseite gehört einem Mandanten und hat Slug, Titel, Beschreibung, Sprache (`de`, `en`),
   Zeitzone (IANA-Name, z. B. `Europe/Berlin`), Veröffentlicht ja/nein und geordnete Gruppen. Jede Gruppe enthält
   Einträge mit Monitor-ID und öffentlichem Namen. Höchstens 20 Gruppen und 100 Einträge je Seite.
2. **Slug** ist clusterweit eindeutig, 3 bis 63 Zeichen aus `a-z`, `0-9` und `-`, ohne `-` am Anfang
   oder Ende. Eine unveröffentlichte, unbekannte oder
   zu einem gesperrten Mandanten gehörende Seite liefert dieselbe 404-Antwort.
3. **Öffentliche Angaben je Eintrag:** Name, Zustand und dessen Beginn, Uptime für 24 h, 7 und 30 Tage und ein Balken je
   Tag für 90 Tage. Ein Tag ist ein Kalendertag in der Zeitzone der Seite, gebildet aus den Stundenwerten.
   Der Zustand wird auf `betriebsbereit`, `eingeschränkt`, `ausgefallen`, `Wartung` und `unbekannt` abgebildet. PENDING
   erscheint als betriebsbereit, weil der Ausfall noch nicht bestätigt ist. Nie öffentlich sind Ziel, Typ,
   Fehlermeldung, Fehlerklasse, Node-Namen, Monitor-ID und Mandant.
4. **Incidents** erscheinen mit Beginn, Ende und betroffenem Eintrag, ohne Ursache. Freitexte des Mandanten zu einem
   Incident sind eine spätere Erweiterung.
5. **Auslieferung** unter `GET /status/{slug}` als HTML und `GET /api/v1/public/status/{slug}` als JSON. Beide nutzen
   denselben öffentlichen Typ. Ein Test vergleicht die JSON-Felder mit einer festen Liste.
6. **Last.** Jeder Voter hält das Ergebnis 30 s im Speicher und berechnet es je Seite nur einmal gleichzeitig.
   `Cache-Control: public, max-age=30`, dazu das Rate-Limit der öffentlichen Endpunkte. Die Seite braucht kein Quorum
   und zeigt bei veraltetem Stand einen Hinweis.
7. **Rechte.** Anlegen und Ändern wie bei Monitoren, Veröffentlichen nur `tenant-admin`. Beides steht im Audit-Log.
8. **Daten.** Tabelle `status_pages` mit dem Dokument als JSON, Befehle `PutStatusPage` und `DeleteStatusPage` in der
   nächsten freien Befehlsstufe. Wird ein Monitor gelöscht, entfallen seine Einträge beim Lesen. Im Backup enthalten.

**Bedingungen des Projektinhabers zu 2B (2026-12-26):** Der Eigenbau bleibt klein, und die Seite sieht nicht wesentlich
schlechter aus als eine Seite mit JavaScript. Daraus folgt:

- **Aufwand.** Nur `html/template` aus der Standardbibliothek, eine Vorlage, eine CSS-Datei und Texte für zwei Sprachen.
  Kein eigenes Framework, keine neue Abhängigkeit. Modell, Rechte, Zwischenspeicher und Editor fallen bei 2A genauso an.
- **Aussehen.** Farben, Abstände und Schrift kommen aus denselben CSS-Variablen wie die SPA, mit hellem und dunklem
  Modus. Tagesbalken, Zustände und auf- und zuklappbare Gruppen brauchen nur HTML und CSS. Es fehlen fließende Live-Updates;
  die Seite lädt sich stattdessen alle 60 s neu.
- **Prüfpunkt.** Die Umsetzung beginnt mit einem Entwurf der fertigen Seite, den der Projektinhaber freigibt. Überzeugt er
  nicht, gilt 2A.

### Offene Fragen an den Projektinhaber

- **F1:** HTML vom Backend (Vorschlag 2B) oder Route in der SPA (2A)?
- **F2:** Eigene Domain erst in der zweiten Stufe (Vorschlag)?
- **F3:** Soll es Seiten mit Passwort geben? Vorschlag: nein, in der ersten Stufe nur öffentlich oder nicht
  veröffentlicht.
- **F4:** Sollen Incidents automatisch erscheinen (Vorschlag) oder erst nach Freigabe durch den Mandanten?

### Freigegebener Entwurf (2026-12-26)

Der Projektinhaber hat den Entwurf der Seite freigegeben. Damit ist der Prüfpunkt erfüllt, und 2B gilt.

- **Aufbau.** Oben steht der Gesamtzustand auf einer Fläche in der Farbe des schlechtesten Zustands, darunter die
  aktuell betroffenen Einträge mit Beginn und Dauer. Es folgen die Gruppen mit Tagesbalken und Uptime, die Legende und
  die behobenen Incidents (14 Tage offen, ältere zugeklappt). Gestörte Tage sind höher als ungestörte, damit die Farbe
  nicht das einzige Merkmal ist.
- **Zeitzone.** Ohne Skript kennt der Server die Zeitzone des Besuchers nicht. Deshalb hat jede Seite eine eigene; alle
  Uhrzeiten nennen sie.
- **Hingenommen.** Beim Neuladen springen auf- und zugeklappte Bereiche in den Ausgangszustand. Der Wert eines einzelnen
  Tages erscheint nur beim Überfahren mit der Maus. Auf schmalen Bildschirmen sind 45 statt 90 Tage zu sehen.
- **API-Tokens** dürfen Statusseiten nicht verwalten. Was öffentlich wird, entscheidet ein angemeldeter Mensch.
- **CSS.** Es steht in der Seite selbst und ist in der CSP über seinen Hash erlaubt. So bleibt es bei einer Antwort.

## Konsequenzen

- Positiv: Kunden des Mandanten sehen den Zustand ohne Konto. Die Trennung von internen und öffentlichen Daten steht im
  Typsystem und wird getestet.
- Negativ / Risiken: Neue Angriffsfläche ohne Anmeldung. HTML aus Mandantentexten verlangt konsequentes Escaping
  (`html/template`, CSP ohne Skripte). Ist der Cluster selbst ausgefallen, ist auch die Statusseite weg; wer das
  vermeiden will, betreibt die Voter an getrennten Standorten.
- Folgearbeiten: Hauptagent: öffentlicher Typ, Veröffentlichungs- und Mandantenprüfung, CSP. Haiku-Agenten: Store,
  Befehle, Vorlage, Editor in Angular, Doku.

## Approval

| Datum      | Status   | Durch  | Anmerkung |
|------------|----------|--------|-----------|
| 2026-12-26 | Proposed | Claude |           |
| 2026-12-26 | Accepted | Projektinhaber | im Chat; offene Fragen wie vorgeschlagen, 2B mit den genannten Bedingungen |
| 2026-12-26 | Accepted | Projektinhaber | im Chat; Entwurf der Seite freigegeben, Feld „Zeitzone“ ergänzt |
