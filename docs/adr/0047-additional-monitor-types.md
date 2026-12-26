# ADR 0047: Weitere Monitortypen in Stufen

|                 |                                                             |
|-----------------|-------------------------------------------------------------|
| **Status**      | Accepted                                                    |
| **Datum**       | 2026-12-26                                                  |
| **Entscheider** | Projektinhaber                                              |
| **Bezug**       | Z-K-02, FA-CHK-01/03/04/14, AP-6.3, ADR 0017, ADR 0030, ADR 0042, ADR 0044 |

## Kontext

AP-6.3 nennt Zertifikats- und Domain-Ablauf, gRPC-Health, SMTP/IMAP, Datenbanken und MQTT. Die Typen unterscheiden
sich stark in Nutzen, Aufwand und Risiko. Ein gemeinsames Arbeitspaket wäre zu groß, um es sinnvoll zu prüfen.

Vorhanden sind: HTTP warnt vor ablaufenden Zertifikaten (DEGRADED). TCP mit TLS zeigt das Ablaufdatum an, warnt aber
nicht. Jede Verbindung läuft über den zentralen Dialer mit SSRF-Schutz (FA-CHK-04).

Ergebnisse der Recherche vom 2026-12-26:

- **RDAP** ist der maschinenlesbare Nachfolger von WHOIS. Im Verzeichnis der IANA fehlen `.de`, `.eu`, `.at`, `.ch` und
  `.io`. Für diese Endungen bleibt WHOIS mit Freitext je Registry.
- `google.golang.org/grpc` ist direkt eingebunden und enthält das Health-Protokoll.
- Bibliotheken: `pgx` (MIT), `go-sql-driver/mysql` (MPL-2.0), `go-redis` (BSD-2-Clause), `go-imap` (MIT).
  Bei `paho.golang` (MQTT, heute indirekt eingebunden) erkennt GitHub keine eindeutige Lizenz.

## Optionen

### Frage 1: Zuschnitt

**1A Alle Typen in einem Arbeitspaket**

- Vorteile: Eine Freigabe.
- Nachteile: Viele neue Abhängigkeiten auf einmal; der einfache Teil wartet auf den schwierigen.

**1B Stufen nach Nutzen und Risiko**

- Vorteile: Stufe 1 kommt ohne neue Abhängigkeit aus.
- Nachteile: AP-6.3 bleibt länger offen.

### Frage 2: Zertifikatsablauf

**2A TCP-Typ um eine Ablaufwarnung erweitern**

- Vorteile: Kein neuer Typ; gleiche Regel wie bei HTTP.
- Nachteile: Dienste mit STARTTLS (SMTP, IMAP) sind nicht erreichbar.

**2B Eigener Typ `certificate`**

- Vorteile: Leicht zu finden.
- Nachteile: Macht fast dasselbe wie TCP mit TLS.

### Frage 3: Mailserver

**3A Nur Begrüßung und STARTTLS, ohne Anmeldung**

- Vorteile: Keine Zugangsdaten, mit der Standardbibliothek machbar.
- Nachteile: Eine defekte Anmeldung bleibt unbemerkt.

**3B Mit Anmeldung**

- Vorteile: Prüft mehr.
- Nachteile: Echte Postfach-Zugangsdaten auf jedem prüfenden Node; Sperren durch häufige Anmeldungen.

### Frage 4: Domain-Ablauf

**4A Nur RDAP**

- Vorteile: Klares Format.
- Nachteile: Deckt `.de` und weitere europäische Endungen nicht ab.

**4B RDAP und WHOIS**

- Vorteile: Mehr Endungen.
- Nachteile: Ein Parser je Registry, der jederzeit brechen kann. Nicht jede Registry nennt ein Ablaufdatum.

**4C Zurückstellen**

- Vorteile: Kein halb nutzbarer Typ.
- Nachteile: Der Wunsch aus Z-K-02 bleibt offen.

## Entscheidung

Vorgeschlagen: **1B, 2A, 3A, 4C**.

| Stufe | Inhalt | Neue Abhängigkeit |
|-------|--------|-------------------|
| 1 | TCP: `tlsExpiryWarningDays`; neuer Typ `grpc`; neuer Typ `mail` | keine |
| 2 | Datenbanken: PostgreSQL, MySQL/MariaDB, Redis; MQTT | je Typ, mit Nachtrag in diesem ADR |
| offen | Domain-Ablauf | – |

1. **TCP.** `tlsExpiryWarningDays` wie bei HTTP. Ohne Angabe gibt es keine Warnung, damit bestehende Monitore durch das
   Update nicht auf DEGRADED wechseln. Bei neuen Monitoren schlägt der Editor 14 Tage vor.
2. **`grpc`.** Ruft `grpc.health.v1.Health/Check` auf, optional mit Dienstname. `SERVING` ist UP; jeder andere Zustand
   ist DOWN mit der Klasse `assertion`. TLS ist Standard. Je Prüfung entsteht eine frische Verbindung über den zentralen
   Dialer. Proxy-Variablen und Service-Config per DNS sind abgeschaltet.
3. **`mail`.** Protokoll `smtp` oder `imap`, Verschlüsselung `none`, `starttls` oder `tls`. Geprüft werden Begrüßung,
   STARTTLS und Zertifikat samt Ablaufwarnung. Es wird weder angemeldet noch eine Nachricht verschickt.
4. **Eingelesene Daten sind begrenzt** (Antwortzeile, Zeilenzahl, Nachrichtengröße). Antworttexte des Ziels werden vor
   der Übernahme in die Meldung gekürzt und von Steuerzeichen befreit.
5. **Gemischte Versionen.** Neue Typen und das neue TCP-Feld sind je an eine Node-Capability gebunden, wie in ADR 0042.
   Ältere Voter und Probes erhalten solche Monitore nicht.
6. **Stufe 2** prüft nur Verbindung, Anmeldung und einen Ping. Eigene SQL-Abfragen sind ausgeschlossen, weil sie Daten
   ändern oder auslesen könnten. Zugangsdaten sind `writeOnly` und damit verschlüsselt und maskiert.

### Offene Fragen an den Projektinhaber

- **F1:** Ist die Reihenfolge richtig, oder sind Datenbanken wichtiger als gRPC und Mail?
- **F2:** Domain-Ablauf zurückstellen (Vorschlag) oder nur mit RDAP anbieten, also ohne `.de`?
- **F3:** Reicht der Mail-Check ohne Anmeldung (Vorschlag)?

## Konsequenzen

- Positiv: Stufe 1 deckt Zertifikate auf beliebigen Ports, gRPC und Mailserver ohne neue Abhängigkeit ab. Schema,
  Befehle und Backup-Format bleiben unverändert, weil die Konfiguration als JSON gespeichert wird.
- Negativ / Risiken: Drei Stellen für TLS-Prüfung (HTTP, TCP, Mail). Die Zertifikatsprüfung wird deshalb zuerst in eine
  gemeinsame Hilfsfunktion gezogen. Mailserver mit Greylisting oder Verbindungslimits können häufige Prüfungen abweisen.
- Folgearbeiten: Hauptagent: gemeinsame TLS-Prüfung, Dialer-Anbindung von gRPC, Schutz vor Umgehung des SSRF-Schutzes.
  Haiku-Agenten: Checker, Tests, Übersetzungen, Doku.

## Approval

| Datum      | Status   | Durch  | Anmerkung |
|------------|----------|--------|-----------|
| 2026-12-26 | Proposed | Claude |           |
| 2026-12-26 | Accepted | Projektinhaber | im Chat; offene Fragen wie vorgeschlagen |
