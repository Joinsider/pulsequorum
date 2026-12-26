# ADR 0048: Post-Quanten-Kryptografie für die Inter-Node-Verbindungen

|                 |                                                             |
|-----------------|-------------------------------------------------------------|
| **Status**      | Proposed                                                    |
| **Datum**       | 2026-12-26                                                  |
| **Entscheider** | Projektinhaber                                              |
| **Bezug**       | FA-PKI-01, FA-PKI-05, NFA-SEC-01, ADR 0006, ADR 0018, ADR 0038, ADR 0039 |

## Kontext

Frage des Projektinhabers zu ADR 0039: Lassen sich für die Cluster-Zertifikate ML-KEM und ML-DSA einsetzen?

Die beiden Verfahren lösen verschiedene Probleme:

| Verfahren | Aufgabe | Bedrohung | Dringlichkeit |
|-----------|---------|-----------|---------------|
| ML-KEM (FIPS 203) | Schlüsselaustausch im TLS-Handshake, **nicht** Teil des Zertifikats | Heute mitschneiden, später entschlüsseln | hoch, wirkt rückwirkend |
| ML-DSA (FIPS 204) | Signatur im Zertifikat und im Handshake | Zertifikat fälschen und sich als Node ausgeben | geringer, braucht einen Quantencomputer zum Zeitpunkt des Angriffs |

**Stand heute (nachgemessen, Go 1.27.5):**

- **ML-KEM ist bereits aktiv.** `internal/pki` setzt keine `CurvePreferences`, und Go bevorzugt den Hybrid aus X25519 und
  ML-KEM-768. Ein Handshake mit unseren `ServerConfig` und `ClientConfig` handelt `X25519MLKEM768` aus. Kein Test
  sichert das ab, und `GODEBUG=tlsmlkem=0` würde es unbemerkt abschalten.
- **ML-DSA wäre möglich.** Go 1.27 hat `crypto/mldsa` und unterstützt ML-DSA in `crypto/x509` und TLS 1.3. Eine Kette aus
  ML-DSA-65-CA und -Blatt funktioniert im gegenseitigen Handshake.
- Unser Code lässt nur ECDSA P-256 zu: `pki.NewKey`, `pki.ParseCA`, `checkLeafKey`, `clusterpki.NodeCert` und die
  FSM-Prüfung in `AddClusterCA`.
- Backups können schon hybride Post-Quanten-Empfänger nutzen (`age1pq1…`, ADR 0038).

**Kosten eines gegenseitigen Handshakes** (Blatt und CA werden gesendet, wie bei uns):

| CA / Blatt | CA-Zertifikat | Blatt | Übertragene Bytes |
|------------|---------------|-------|-------------------|
| ECDSA P-256 / ECDSA P-256 | 337 | 372 | 4 775 |
| ML-DSA-65 / ML-DSA-65 | 5 463 | 5 498 | 31 755 |

Die Rechenzeit unterscheidet sich lokal nicht nennenswert (je rund 2 ms einschließlich TCP). Über weite Strecken können
die größeren Nachrichten eine zusätzliche Umlaufzeit kosten. Verbindungen leben bis zu einer Stunde, das fällt also
kaum ins Gewicht.

**Fristen:** NIST IR 8547 (final, Oktober 2026) stuft ECDSA P-256 laut Sekundärquellen nach 2030 als „deprecated“ ein und
lässt es nach 2035 nicht mehr zu. Die Cluster-CA läuft 10 Jahre. Eine heute erzeugte CA läuft also bis 2036.

## Optionen

### Option A: Nichts ändern

- Vorteile: Kein Aufwand. Der Schutz gegen Mitschneiden besteht schon.
- Nachteile: Er hängt an einer Voreinstellung von Go. Ein Wechsel der Signatur ist nicht möglich.

### Option B: ML-KEM festschreiben, ML-DSA-65 wählbar machen

- Vorteile: Der bestehende Schutz ist garantiert und getestet. Wer ML-DSA braucht, wechselt über die CA-Rotation aus
  ADR 0039 ohne Neuaufbau. ECDSA bleibt der erprobte Standard.
- Nachteile: Zwei Algorithmen sind zu testen. Der Schlüsseltyp muss an mehreren Stellen verallgemeinert werden.

### Option C: ML-DSA-65 sofort als Standard

- Vorteile: Vor `v0.0.1` gibt es keine Bestandscluster. Eine spätere Umstellung entfiele.
- Nachteile: Die Go-Implementierung ist erst seit August 2026 stabil veröffentlicht. Reine ML-DSA-Zertifikate haben keinen
  klassischen Rückhalt, falls sich das Verfahren oder die Implementierung als fehlerhaft erweist. Werkzeuge der
  Betreiber (ältere OpenSSL-Versionen) können sie nicht anzeigen.

### Option D: Zusammengesetzte Signaturen (ECDSA und ML-DSA)

- Vorteile: Sicher, solange eines der Verfahren hält.
- Nachteile: Die Go-Standardbibliothek unterstützt sie nicht. Eigene Kryptografie im TLS-Pfad kommt nicht in Frage.

## Entscheidung

Vorgeschlagen: **Option B**, in zwei unabhängigen Stufen.

1. **Stufe 1, ML-KEM festschreiben.** `ServerConfig`, `ClientConfig` und `JoinClientConfig` erlauben nur noch hybride
   Verfahren mit ML-KEM. Ein Test prüft das ausgehandelte Verfahren. Eine Verbindung ohne ML-KEM kommt nicht zustande.
   Alle Nodes nutzen Go 1.27, einen klassischen Rückfall braucht es nicht.
2. **Stufe 2, ML-DSA-65 wählbar.** `pulsequorum admin ca rotate --algorithm ml-dsa-65` erzeugt eine CA mit diesem
   Verfahren, die Blätter folgen dem Verfahren der aktiven CA. Ein gemischter Aufbau (ML-DSA-CA mit ECDSA-Blatt) wird
   nicht angeboten: Er kostet Bandbreite, und das Blatt bliebe angreifbar.
3. **Neue Befehlsstufe** für Stufe 2, weil ältere Voter eine solche CA in `AddClusterCA` ablehnen und der Zustand sonst
   auseinanderliefe. Die Nummer vergibt die Umsetzung.
4. **Standard bleibt ECDSA P-256.** Ob ML-DSA der Standard für neue Cluster wird, entscheidet ein eigener ADR, sobald die
   Go-Implementierung länger im Einsatz ist, spätestens 2029.
5. **Pflichtenheft:** FA-PKI-01 nennt Ed25519 und ECDSA P-256. Mit Stufe 2 kommt ML-DSA-65 dazu.

Nicht Teil dieses ADR sind die Browser-Verbindungen (TLS endet am Reverse-Proxy des Betreibers) und die Signaturen der
Sitzungs-Tokens, die nur kurz gelten.

### Offene Fragen an den Projektinhaber

- **F1:** Option B (Vorschlag) oder gleich Option C?
- **F2:** Stufe 1 noch vor `v0.0.1` umsetzen? Vorschlag: ja, sie ist klein.
- **F3:** Stufe 2 nach `v0.0.1`? Vorschlag: ja.

## Konsequenzen

- Positiv: Aufgezeichneter Cluster-Verkehr bleibt auch gegen Quantencomputer geschützt, und das ist nachweisbar. Der
  Wechsel der Signatur ist vorbereitet, bevor Fristen greifen.
- Negativ / Risiken: Nodes mit abgeschaltetem ML-KEM können nicht beitreten. Handshakes mit ML-DSA sind rund siebenmal so
  groß. Der gemischte Zustand während der Rotation (alte Kette ECDSA, neue ML-DSA) braucht eigene Tests.
- Folgearbeiten: Hauptagent, weil PKI: Schlüsseltyp in `internal/pki` und `clusterpki`, FSM-Prüfung, CLI-Option, Tests.
  Haiku-Agenten: Doku nach Vorgabe.

## Approval

| Datum      | Status   | Durch  | Anmerkung |
|------------|----------|--------|-----------|
| 2026-12-26 | Proposed | Claude |           |
