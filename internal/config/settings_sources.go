package config

import (
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"strings"
)

// Sources saved by the Settings screen used to replace config.yaml's
// sources whole. Site 2026-12-10: OpenShift sources saved in v1.0.9 (token
// style) kept winning after config.yaml and the Secret moved them to user
// name + password; OpenShift then saw no credential ("system:anonymous",
// 403) and no restart or Secret change helped.
//
// Now, per source (by name):
//   - Sign-in fields (credFields) follow config.yaml when config.yaml changed
//     them after the screen saved the source (SourcesBase holds a hash of
//     config.yaml's sign-in fields at save time), or when the overlay was saved
//     before this rule and config.yaml has any sign-in field set.
//   - A source config.yaml gained after the save is added (SourcesKnown holds
//     config.yaml's names at save time). Overlays saved before this rule
//     do not add any: a source deleted on the screen must stay deleted.

// credFields are a source's sign-in and TLS-trust settings.
func credFields(s *Source) []*string {
	return []*string{&s.Username, &s.PasswordFile, &s.PasswordEnv, &s.TokenFile, &s.TokenEnv, &s.CAFile,
		&s.TLSServerName, &s.OCP.ThanosTokenFile, &s.OCP.ThanosTokenEnv, &s.OCP.ThanosCAFile,
		&s.OCP.OAuthURL, &s.OCP.OAuthCAFile}
}

func credHash(s Source) string {
	h := sha256.New()
	for _, f := range credFields(&s) {
		h.Write([]byte(*f + "\x00"))
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

func hasCreds(s Source) bool {
	for _, f := range credFields(&s) {
		if *f != "" {
			return true
		}
	}
	return false
}

func srcKey(name string) string { return strings.ToLower(strings.TrimSpace(name)) }

// StampSources records config.yaml's sources as they are when the screen
// saves its sources (see mergeSources).
func (o *Overlay) StampSources(base *Config) {
	if o == nil || o.Sources == nil {
		return
	}
	o.SourcesBase = map[string]string{}
	o.SourcesKnown = nil
	for _, s := range base.Sources {
		o.SourcesBase[srcKey(s.Name)] = credHash(s)
		o.SourcesKnown = append(o.SourcesKnown, srcKey(s.Name))
	}
}

// mergeSources is the overlay's sources with config.yaml's later changes.
func (o *Overlay) mergeSources(base []Source) []Source {
	byName := map[string]Source{}
	for _, s := range base {
		byName[srcKey(s.Name)] = s
	}
	out := make([]Source, 0, len(*o.Sources))
	in := map[string]bool{}
	for _, s := range *o.Sources {
		k := srcKey(s.Name)
		in[k] = true
		b, ok := byName[k]
		if ok && b.Type == s.Type && o.configCredsWin(b) && credHash(b) != credHash(s) {
			dst, src := credFields(&s), credFields(&b)
			for i := range dst {
				*dst[i] = *src[i]
			}
			slog.Info("settings: source sign-in taken from config.yaml (changed there after the screen saved it)", "source", s.Name)
		}
		out = append(out, s)
	}
	if o.SourcesKnown != nil {
		known := map[string]bool{}
		for _, n := range o.SourcesKnown {
			known[n] = true
		}
		for _, b := range base {
			if k := srcKey(b.Name); !in[k] && !known[k] {
				out = append(out, b) // new in config.yaml since the save
			}
		}
	}
	return out
}

// configCredsWin: config.yaml's sign-in for b changed after the overlay
// was saved, or the overlay predates the stamp and config.yaml sets one.
func (o *Overlay) configCredsWin(b Source) bool {
	if o.SourcesBase == nil {
		return hasCreds(b)
	}
	h, ok := o.SourcesBase[srcKey(b.Name)]
	return !ok || h != credHash(b)
}
