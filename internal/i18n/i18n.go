// Package i18n holds every user-facing message in English and German. The
// wording is not public API; kinds and reasons are. German uses Swiss
// spelling ("ss"), the informal "du" and no em dashes.
package i18n

import "fmt"

// Languages.
const (
	EN = "en"
	DE = "de"
)

// T returns the message for key in lang. Unknown languages fall back to
// English; an unknown key returns the key so a gap is visible.
func T(lang, key string, args ...any) string {
	m, ok := catalog[key]
	if !ok {
		return key
	}
	s, ok := m[lang]
	if !ok {
		s = m[EN]
	}
	if len(args) == 0 {
		return s
	}
	return fmt.Sprintf(s, args...)
}

// Has reports whether key exists in both languages.
func Has(key string) bool {
	m, ok := catalog[key]
	return ok && m[EN] != "" && m[DE] != ""
}

// Normalize maps a LANG-like value to en or de.
func Normalize(v string) string {
	if len(v) >= 2 && (v[:2] == "de" || v[:2] == "DE") {
		return DE
	}
	return EN
}

// ErrorKey is the catalog key for a kind and optional reason.
func ErrorKey(kind, reason string) string {
	if reason == "" {
		return "kind." + kind
	}
	return "reason." + kind + "." + reason
}

var catalog = map[string]map[string]string{
	// Kinds.
	"kind.auth":             {EN: "not signed in or not connected", DE: "nicht angemeldet oder nicht verbunden"},
	"kind.consent_required": {EN: "an administrator must consent first; ask them to run the command in the details", DE: "zuerst muss ein Admin zustimmen; bitte ihn, den Befehl aus den Details auszuführen"},
	"kind.connecting":       {EN: "the connection was renewed moments ago; try once more in two minutes", DE: "die Verbindung wurde eben erneuert; versuche es in zwei Minuten einmal"},
	"kind.changed":          {EN: "someone changed the file since you pulled it; nothing was written", DE: "jemand hat die Datei seit dem Holen geändert; nichts wurde geschrieben"},
	"kind.exists":           {EN: "the name is taken; nothing was written", DE: "den Namen gibt es schon; nichts wurde geschrieben"},
	"kind.gone":             {EN: "the file was deleted, renamed or moved since you pulled it", DE: "die Datei wurde seit dem Holen gelöscht, umbenannt oder verschoben"},
	"kind.locked":           {EN: "the file is open or locked in the storage; nothing was written", DE: "die Datei ist in der Ablage offen oder gesperrt; nichts wurde geschrieben"},
	"kind.forbidden":        {EN: "this account has no permission for that in the storage", DE: "dieses Konto hat dafür in der Ablage kein Recht"},
	"kind.proxy_refused":    {EN: "the platform does not allow this request", DE: "die Plattform lässt diese Anfrage nicht zu"},
	"kind.server":           {EN: "the storage answered with an error; try again later", DE: "die Ablage hat mit einem Fehler geantwortet; versuche es später nochmals"},
	"kind.transport":        {EN: "network error or timeout; nothing was written", DE: "Netzfehler oder Zeitgrenze; nichts wurde geschrieben"},
	"kind.busy":             {EN: "busy; try again later", DE: "gerade belegt; versuche es später nochmals"},
	"kind.outcome_unknown":  {EN: "the write may have arrived; the next call clears it up, do not retry by hand", DE: "das Schreiben ist vielleicht angekommen; der nächste Aufruf klärt es, wiederhole es nicht von Hand"},
	"kind.local_busy":       {EN: "a program holds the local copy open", DE: "ein Programm hält die lokale Kopie offen"},
	"kind.no_local_room":    {EN: "not enough local space for the copies", DE: "zu wenig Platz für die Kopien"},
	"kind.rate_limited":     {EN: "the storage is limiting requests; do not retry before the time in the details", DE: "die Ablage begrenzt die Anfragen; versuche es nicht vor der Zeit in den Details"},
	"kind.no_remote_room":   {EN: "the storage is full", DE: "die Ablage ist voll"},
	"kind.not_found":        {EN: "not found, or not visible to this account; try files search", DE: "nicht gefunden oder für dieses Konto unsichtbar; versuche files search"},
	"kind.no_folder":        {EN: "the folder does not exist; create it with files mkdir if it belongs there", DE: "den Ordner gibt es nicht; lege ihn mit files mkdir an, wenn er dorthin gehört"},
	"kind.invalid_name":     {EN: "the name is not valid", DE: "der Name ist ungültig"},
	"kind.incomplete":       {EN: "more than 50 hits; search more precisely", DE: "mehr als 50 Treffer; suche genauer"},
	"kind.refused":          {EN: "refused by a safeguard", DE: "von einer Schutzregel verweigert"},
	"kind.usage":            {EN: "invalid call", DE: "ungültiger Aufruf"},

	// Reasons.
	"reason.auth.not_connected":            {EN: "this account is not connected; ask the person to connect it", DE: "dieses Konto ist nicht verbunden; bitte die Person, es zu verbinden"},
	"reason.auth.reconnect_required":       {EN: "the sign-in expired or was revoked; the person must sign in again", DE: "die Anmeldung ist abgelaufen oder widerrufen; die Person muss sich neu anmelden"},
	"reason.auth.stopped":                  {EN: "stopped after a rejected sign-in; files sends nothing until the person signs in again", DE: "nach einer abgelehnten Anmeldung gestoppt; files schickt nichts mehr, bis sich die Person neu anmeldet"},
	"reason.gone.deleted":                  {EN: "the file was deleted since you pulled it; tell the person, do not create it again", DE: "die Datei wurde seit dem Holen gelöscht; sag es der Person und lege sie nicht neu an"},
	"reason.gone.moved":                    {EN: "someone moved the file; pull it at its new place and carry your change over", DE: "jemand hat die Datei verschoben; hol sie am neuen Ort und trag deine Änderung dort nach"},
	"reason.locked.editing":                {EN: "someone has the file open; write your version under a new name next to it and tell the person", DE: "jemand hat die Datei offen; schreib deine Fassung unter einem neuen Namen daneben und sag es der Person"},
	"reason.locked.lock":                   {EN: "the file is locked; write your version under a new name next to it and tell the person", DE: "die Datei ist gesperrt; schreib deine Fassung unter einem neuen Namen daneben und sag es der Person"},
	"reason.locked.checkout":               {EN: "the file is checked out; write your version under a new name next to it and tell the person", DE: "die Datei ist ausgecheckt; schreib deine Fassung unter einem neuen Namen daneben und sag es der Person"},
	"reason.server.status":                 {EN: "the storage answered with an error status", DE: "die Ablage hat mit einem Fehlerstatus geantwortet"},
	"reason.server.unexpected":             {EN: "the storage answered with something unexpected", DE: "die Ablage hat etwas Unerwartetes geantwortet"},
	"reason.transport.timeout":             {EN: "the request timed out; nothing was written", DE: "die Anfrage hat die Zeitgrenze überschritten; nichts wurde geschrieben"},
	"reason.transport.network":             {EN: "network error; nothing was written", DE: "Netzfehler; nichts wurde geschrieben"},
	"reason.busy.copy_locked":              {EN: "another files call is working on this account; try again shortly", DE: "ein anderer Aufruf von files arbeitet an diesem Konto; versuche es gleich nochmals"},
	"reason.busy.version_unstable":         {EN: "the file changed while it was loading; try again later", DE: "die Datei hat sich beim Laden geändert; versuche es später nochmals"},
	"reason.local_busy.open_file":          {EN: "a program holds the local copy open; close it", DE: "ein Programm hält die lokale Kopie offen; schliesse es"},
	"reason.local_busy.pending_local_move": {EN: "a local move is still open; the next call finishes it", DE: "ein lokales Verschieben ist noch offen; der nächste Aufruf schliesst es ab"},
	"reason.rate_limited.lockout":          {EN: "the storage blocks this address after failed sign-ins; tell the person", DE: "die Ablage sperrt diese Adresse nach Fehlversuchen; sag es der Person"},
	"reason.rate_limited.throttle":         {EN: "too many requests; wait until the time in the details", DE: "zu viele Anfragen; warte bis zur Zeit in den Details"},
	"reason.invalid_name.collision":        {EN: "the name differs from another only in case or Unicode form", DE: "der Name unterscheidet sich von einem anderen nur in Gross- und Kleinschreibung oder Unicode-Form"},
	"reason.invalid_name.reserved":         {EN: "the name is reserved or ends with a dot or space", DE: "der Name ist reserviert oder endet mit Punkt oder Leerzeichen"},
	"reason.invalid_name.encoding":         {EN: "the name is not valid Unicode or leaves the account root", DE: "der Name ist kein gültiges Unicode oder führt aus der Wurzel des Kontos"},
	"reason.invalid_name.rejected":         {EN: "the storage rejects this name", DE: "die Ablage lehnt diesen Namen ab"},
	"reason.refused.read_only":             {EN: "this account is read-only", DE: "dieses Konto ist nur lesbar"},
	"reason.refused.side_copy":             {EN: "side files never go out", DE: "Fassungen daneben gehen nie hinaus"},
	"reason.refused.other_account":         {EN: "the copy belongs to another account", DE: "die Kopie gehört zu einem anderen Konto"},
	"reason.refused.sync_folder":           {EN: "the copies folder lies in a sync client's folder; choose another one", DE: "der Ordner der Kopien liegt im Ordner eines Sync-Clients; wähle einen anderen"},
	"reason.refused.checkout_required":     {EN: "this library requires check-out; it is read-only for files", DE: "diese Bibliothek verlangt Auschecken; für files ist sie nur lesbar"},
	"reason.refused.no_precondition":       {EN: "a write without a precondition was stopped before it left", DE: "ein Schreiben ohne Vorbedingung wurde gestoppt, bevor es hinausging"},
	"reason.refused.too_large":             {EN: "the file is larger than this storage accepts in one request", DE: "die Datei ist grösser, als diese Ablage in einer Anfrage annimmt"},
	"reason.refused.root":                  {EN: "the account root, team folders, libraries and shares are never moved", DE: "die Wurzel, Teamordner, Bibliotheken und Freigaben werden nie verschoben"},
	"reason.refused.cross_root":            {EN: "moves stay inside one top-level folder", DE: "verschoben wird nur innerhalb eines Oberordners"},
	"reason.refused.force_required":        {EN: "moving a folder needs --force; repeat only on the person's explicit request", DE: "einen Ordner verschieben braucht --force; wiederhole es nur auf ausdrücklichen Auftrag der Person"},
	"reason.refused.move_disabled":         {EN: "moving is switched off for this account", DE: "Verschieben ist für dieses Konto ausgeschaltet"},
	"reason.refused.local_target_taken":    {EN: "the local target already exists", DE: "das lokale Ziel gibt es schon"},
	"reason.refused.local_rename":          {EN: "this is a copy renamed in the shell; rename with files mv instead", DE: "das ist eine in der Shell umbenannte Kopie; benenne mit files mv um"},
	"reason.refused.not_same_item":         {EN: "a different item lies at that path", DE: "unter diesem Pfad liegt ein anderes Element"},
	"reason.refused.copies_budget":         {EN: "the copies would exceed the account's budget; drop unchanged copies with files drop or pull less", DE: "die Kopien würden das Budget des Kontos überschreiten; entferne unveränderte Kopien mit files drop oder hol weniger"},
	"reason.refused.modified_copy":         {EN: "a modified or new copy is never dropped", DE: "eine geänderte oder neue Kopie wird nie entfernt"},
	"reason.refused.not_yet":               {EN: "not available in this version", DE: "in dieser Version noch nicht verfügbar"},
	"reason.refused.unmerged_side":         {EN: "merge the side file into the copy and remove it with files drop first", DE: "arbeite zuerst die Fassung daneben in die Kopie ein und entferne sie mit files drop"},
	"reason.refused.proxy_mode":            {EN: "in proxy mode the proxy signs in, not files", DE: "im Proxy-Modus meldet sich der Proxy an, nicht files"},
	"reason.refused.proxyonly_build":       {EN: "this build runs in proxy mode only and cannot sign in", DE: "dieser Build läuft nur im Proxy-Modus und kann sich nicht anmelden"},

	// CLI.
	"cli.no_accounts":     {EN: "No accounts configured. Add one with files config set.", DE: "Keine Konten eingerichtet. Lege eines mit files config set an."},
	"cli.unknown_account": {EN: "unknown account %q", DE: "unbekanntes Konto %q"},
	"cli.need_account":    {EN: "several accounts and no default; pass --account or set default_account", DE: "mehrere Konten und kein Standard; gib --account an oder setze default_account"},
	"cli.backend_missing": {EN: "backend %q is not available in this version", DE: "die Ablage %q gibt es in dieser Version noch nicht"},
	"cli.skipped_new":     {EN: "%d new file(s) not pushed; name them or use --new", DE: "%d neue Datei(en) nicht zurückgeschrieben; nenne sie einzeln oder nimm --new"},
	"cli.mode_bad":        {EN: "FILES_MODE must be local or proxy", DE: "FILES_MODE muss local oder proxy sein"},
	"cli.proxy_config":    {EN: "proxy mode needs FILES_CONFIG", DE: "der Proxy-Modus braucht FILES_CONFIG"},
	"cli.config_read":     {EN: "cannot read the config: %s", DE: "die Konfiguration lässt sich nicht lesen: %s"},
	"cli.overlap":         {EN: "the copies folders of %q and %q overlap", DE: "die Ordner der Kopien von %q und %q überlappen sich"},
	"cli.unknown_key":     {EN: "unknown config key %q", DE: "unbekannter Schlüssel %q"},
	"cli.need_subcommand": {EN: "%s needs a subcommand: %s", DE: "%s braucht einen Unterbefehl: %s"},
	"cli.proxy_readonly":  {EN: "in proxy mode the config is read-only", DE: "im Proxy-Modus ist die Konfiguration nur lesbar"},

	// Sign-in.
	"auth.open":                 {EN: "To let files reach %s, open this address and allow the access:\n  %s", DE: "Damit files auf %s zugreifen kann, öffne diese Adresse und erlaube den Zugriff:\n  %s"},
	"auth.waiting":              {EN: "Waiting for your approval (up to 20 minutes) ...", DE: "Ich warte auf deine Freigabe (bis zu 20 Minuten) ..."},
	"auth.signed_in":            {EN: "Account %s: signed in as %s (credential in the %s).", DE: "Konto %s: angemeldet als %s (Zugang im Speicher %s)."},
	"auth.file_fallback":        {EN: "The keychain cannot be used here, so the credential is in a file only you can read: %s", DE: "Der Schlüsselbund lässt sich hier nicht nutzen. Der Zugang liegt darum in einer Datei, die nur du lesen kannst: %s"},
	"auth.signed_out":           {EN: "Account %s: signed out, the app password is revoked.", DE: "Konto %s: abgemeldet, das App-Passwort ist widerrufen."},
	"auth.signed_out_stopped":   {EN: "Account %s: signed out here. The storage had already rejected the app password, so files did not send it again; remove it under Settings > Security if it is still listed.", DE: "Konto %s: hier abgemeldet. Die Ablage hatte das App-Passwort schon abgelehnt, darum hat files es nicht noch einmal geschickt. Entferne es unter Einstellungen > Sicherheit, falls es dort noch steht."},
	"auth.signed_out_blocked":   {EN: "Account %s: signed out here. The storage blocks this address for now, so files did not send the app password to revoke it; remove it under Settings > Security.", DE: "Konto %s: hier abgemeldet. Die Ablage sperrt diese Adresse gerade, darum hat files das App-Passwort nicht zum Widerrufen geschickt. Entferne es unter Einstellungen > Sicherheit."},
	"auth.signed_out_unrevoked": {EN: "Account %s: signed out here, but the storage could not be reached to revoke the app password; remove it under Settings > Security.", DE: "Konto %s: hier abgemeldet, aber die Ablage war nicht erreichbar, um das App-Passwort zu widerrufen. Entferne es unter Einstellungen > Sicherheit."},
	"auth.other_server":         {EN: "the stored sign-in belongs to another server or login than the account; sign in again with files auth login", DE: "die gespeicherte Anmeldung gehört zu einem anderen Server oder Login als das Konto. Melde dich neu an mit files auth login"},
	"auth.signed_out_kdrive":    {EN: "Account %s: signed out here. Revoke the token in your Infomaniak profile under API tokens.", DE: "Konto %s: hier abgemeldet. Widerrufe das Token in deinem Infomaniak-Profil unter API-Tokens."},
	"auth.nothing":              {EN: "Account %s: no credential is stored.", DE: "Konto %s: es ist kein Zugang gespeichert."},
	"auth.need_server":          {EN: "account %s has no server; set it with files config set account.<name>.server https://...", DE: "das Konto %s hat keinen Server; setze ihn mit files config set account.<name>.server https://..."},
	"auth.need_token_stdin":     {EN: "kDrive signs in with a personal API token (scope drive): pipe it in with --token-stdin", DE: "kDrive meldet sich mit einem persönlichen API-Token an (Bereich drive): gib es mit --token-stdin über stdin hinein"},
	"auth.other_login":          {EN: "signed in as %q, but the account is set up for %q; nothing is stored and the app password is revoked", DE: "angemeldet als %q, eingerichtet ist aber %q; nichts ist gespeichert und das App-Passwort ist widerrufen"},
	"auth.store_bad":            {EN: "the stored credential cannot be used: %s; sign in again with files auth login", DE: "der gespeicherte Zugang lässt sich nicht nutzen: %s; melde dich mit files auth login neu an"},

	// Setup.
	"init.need_terminal":   {EN: "files init asks questions and needs a terminal; on a server use files config set", DE: "files init stellt Fragen und braucht ein Terminal; auf einem Server nimmst du files config set"},
	"init.name":            {EN: "Name of the account (lower case, e.g. firma)", DE: "Name des Kontos (klein geschrieben, z. B. firma)"},
	"init.bad_name":        {EN: "the name takes lower-case letters, digits, - and _ (up to 32)", DE: "der Name besteht aus Kleinbuchstaben, Ziffern, - und _ (bis 32 Zeichen)"},
	"init.backend":         {EN: "Storage (nextcloud, kdrive, sharepoint)", DE: "Ablage (nextcloud, kdrive, sharepoint)"},
	"init.bad_backend":     {EN: "the storage is one of nextcloud, kdrive, sharepoint", DE: "die Ablage ist nextcloud, kdrive oder sharepoint"},
	"init.server":          {EN: "Address of the Nextcloud (https://...)", DE: "Adresse der Nextcloud (https://...)"},
	"init.bad_server":      {EN: "the address must start with https://", DE: "die Adresse muss mit https:// beginnen"},
	"init.login":           {EN: "Login (optional, checked at sign-in)", DE: "Login (freiwillig, wird bei der Anmeldung geprüft)"},
	"init.copies":          {EN: "Folder for the local copies", DE: "Ordner für die lokalen Kopien"},
	"init.taken":           {EN: "an account named %s exists already", DE: "ein Konto namens %s gibt es schon"},
	"init.saved":           {EN: "Account %s saved in %s.", DE: "Konto %s gespeichert in %s."},
	"init.sign_in_now":     {EN: "Sign in now? (y/n)", DE: "Jetzt anmelden? (j/n)"},
	"init.kdrive_next":     {EN: "Next: create a personal API token (scope drive) in your Infomaniak profile and run: files auth login --account %s --token-stdin", DE: "Als Nächstes: erstelle in deinem Infomaniak-Profil ein persönliches API-Token (Bereich drive) und führe aus: files auth login --account %s --token-stdin"},
	"init.sharepoint_next": {EN: "SharePoint arrives in a later version; the account is saved.", DE: "SharePoint kommt in einer späteren Version; das Konto ist gespeichert."},
}
