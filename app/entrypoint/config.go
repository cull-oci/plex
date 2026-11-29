package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha1"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
	"uuid"
)

const claimEndpoint = "https://api.plex.tv/api/claim/exchange"

var (
	preferenceName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*$`)
	processedID    = regexp.MustCompile(`^[[:xdigit:]]{40}$`)
)

func loadPreferences(path string) (map[string]string, error) {
	var prefs map[string]string
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return make(map[string]string), nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	dec := xml.NewDecoder(f)
	for {
		token, err := dec.Token()
		if err == io.EOF {
			if prefs == nil {
				return nil, errors.New("missing Preferences element")
			}
			return prefs, nil
		}
		if err != nil {
			return nil, err
		}
		switch t := token.(type) {
		case xml.StartElement:
			if prefs != nil || t.Name != (xml.Name{Local: "Preferences"}) {
				return nil, errors.New("expected a single Preferences element without children")
			}
			prefs = make(map[string]string)
			for _, attr := range t.Attr {
				key := attr.Name.Local
				if attr.Name.Space != "" || key == "xmlns" {
					return nil, errors.New("unexpected namespaced attribute")
				}
				if _, exists := prefs[key]; exists {
					return nil, fmt.Errorf("duplicate preference %q", key)
				}
				prefs[key] = attr.Value
			}
		case xml.CharData:
			if len(bytes.TrimSpace(t)) != 0 {
				return nil, errors.New("unexpected text in preferences document")
			}
		}
	}
}

func savePreferences(path string, prefs map[string]string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".Preferences.xml.*.tmp")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()

	var doc struct {
		XMLName xml.Name   `xml:"Preferences"`
		Attrs   []xml.Attr `xml:",any,attr"`
	}
	for _, key := range slices.Sorted(maps.Keys(prefs)) {
		doc.Attrs = append(doc.Attrs, xml.Attr{Name: xml.Name{Local: key}, Value: prefs[key]})
	}
	if _, err := f.WriteString(xml.Header); err != nil {
		return errors.Join(err, f.Close())
	}
	if err := xml.NewEncoder(f).Encode(doc); err != nil {
		return errors.Join(err, f.Close())
	}
	if _, err := f.WriteString("\n"); err != nil {
		return errors.Join(err, f.Close())
	}
	if err := f.Sync(); err != nil {
		return errors.Join(err, f.Close())
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// encoding/xml silently replaces characters that XML 1.0 cannot represent.
func validXMLValue(value string) bool {
	return utf8.ValidString(value) && !strings.ContainsFunc(value, func(r rune) bool {
		return r < 0x20 && r != '\t' && r != '\n' && r != '\r' || r == 0xfffe || r == 0xffff
	})
}

func environmentOverrides() (map[string]string, error) {
	overrides := make(map[string]string)
	var names []string
	for _, entry := range os.Environ() {
		if strings.HasPrefix(entry, "PLEX_PREFERENCE_") {
			name, _, _ := strings.Cut(entry, "=")
			names = append(names, name)
		}
	}
	slices.Sort(names)
	for _, name := range names {
		key, value, ok := strings.Cut(os.Getenv(name), "=")
		if !ok || key == "xmlns" || !preferenceName.MatchString(key) || !validXMLValue(value) {
			return nil, fmt.Errorf("invalid preference in %q", name)
		}
		overrides[key] = value
	}
	return overrides, nil
}

func ensureIdentity(prefs map[string]string) {
	if prefs["MachineIdentifier"] == "" {
		prefs["MachineIdentifier"] = uuid.NewV4().String()
	}
	if !processedID.MatchString(prefs["ProcessedMachineIdentifier"]) {
		sum := sha1.Sum([]byte(prefs["MachineIdentifier"] + "- Plex Media Server"))
		prefs["ProcessedMachineIdentifier"] = fmt.Sprintf("%x", sum)
	}
}

func resolveClaimToken() (string, error) {
	if claim := cmp.Or(strings.TrimSpace(os.Getenv("PLEX_CLAIM_TOKEN")), strings.TrimSpace(os.Getenv("PLEX_CLAIM"))); claim != "" {
		return claim, nil
	}
	path := os.Getenv("PLEX_CLAIM_FILE")
	if path == "" {
		return "", nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", errors.New("could not read PLEX_CLAIM_FILE")
	}
	return strings.TrimSpace(string(data)), nil
}

func claimIfNeeded(ctx context.Context, endpoint string, prefs map[string]string) error {
	if prefs["PlexOnlineToken"] != "" {
		return nil
	}
	claim, err := resolveClaimToken()
	if err != nil || claim == "" {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"?token="+url.QueryEscape(claim), nil)
	if err != nil {
		return errors.New("invalid claim request")
	}
	req.Header.Set("X-Plex-Client-Identifier", prefs["ProcessedMachineIdentifier"])
	req.Header.Set("X-Plex-Product", "Plex Media Server")
	req.Header.Set("X-Plex-Version", "1.1")
	req.Header.Set("X-Plex-Provides", "server")
	req.Header.Set("X-Plex-Platform", "Linux")
	req.Header.Set("X-Plex-Platform-Version", "1.0")
	req.Header.Set("X-Plex-Device-Name", "PlexMediaServer")
	req.Header.Set("X-Plex-Device", "Linux")

	client := &http.Client{
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return errors.New("claim request could not reach Plex")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("claim request returned HTTP %d", resp.StatusCode)
	}

	var result struct {
		Token string `xml:"authentication-token"`
	}
	if err := xml.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&result); err != nil {
		return errors.New("invalid claim response")
	}
	token := strings.TrimSpace(result.Token)
	if token == "" {
		return errors.New("claim response has no authentication token")
	}
	prefs["PlexOnlineToken"] = token
	return nil
}

func purgeCodecs(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", path)
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	opened, err := root.Stat(".")
	if err != nil {
		return err
	}
	if !os.SameFile(info, opened) {
		return errors.New("codec directory changed during startup")
	}
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Name() != ".device-id" {
			if err := root.RemoveAll(entry.Name()); err != nil {
				return err
			}
		}
	}
	return nil
}

func configurePlex(ctx context.Context) error {
	return configurePlexWithEndpoint(ctx, claimEndpoint)
}

func configurePlexWithEndpoint(ctx context.Context, endpoint string) error {
	supportDir := cmp.Or(os.Getenv("PLEX_MEDIA_SERVER_APPLICATION_SUPPORT_DIR"), "/config/Library/Application Support")
	pmsDir := filepath.Join(supportDir, "Plex Media Server")
	path := filepath.Join(pmsDir, "Preferences.xml")
	original, err := loadPreferences(path)
	if err != nil {
		return fmt.Errorf("load %s: %w", path, err)
	}
	overrides, err := environmentOverrides()
	if err != nil {
		return err
	}

	prefs := maps.Clone(original)
	if v := cmp.Or(os.Getenv("ADVERTISE_IP"), os.Getenv("PLEX_ADVERTISE_URL")); v != "" {
		prefs["customConnections"] = v
	}
	if v := cmp.Or(os.Getenv("ALLOWED_NETWORKS"), os.Getenv("PLEX_NO_AUTH_NETWORKS")); v != "" {
		prefs["allowedNetworks"] = v
	}
	prefs["TranscoderTempDirectory"] = cmp.Or(prefs["TranscoderTempDirectory"], "/transcode")
	maps.Copy(prefs, overrides)
	if id, ok := overrides["MachineIdentifier"]; ok && id != original["MachineIdentifier"] {
		if _, hasProcessed := overrides["ProcessedMachineIdentifier"]; !hasProcessed {
			delete(prefs, "ProcessedMachineIdentifier")
		}
	}
	ensureIdentity(prefs)
	claimErr := claimIfNeeded(ctx, endpoint, prefs)
	if err := ctx.Err(); err != nil {
		return err
	}
	if claimErr != nil {
		fmt.Fprintf(os.Stderr, "Warning: %v\n", claimErr)
	}

	if !maps.Equal(original, prefs) {
		if err := savePreferences(path, prefs); err != nil {
			return err
		}
	}
	_ = os.Remove(filepath.Join(pmsDir, "plexmediaserver.pid"))
	if os.Getenv("PLEX_PURGE_CODECS") == "true" {
		return purgeCodecs(filepath.Join(pmsDir, "Codecs"))
	}
	return nil
}
