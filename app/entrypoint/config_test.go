package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestClaimResponse(t *testing.T) {
	const claim = "dummy-sensitive-claim"
	t.Setenv("PLEX_CLAIM_TOKEN", claim)
	for _, tc := range []struct {
		name                       string
		status                     int
		body, wantToken, wantError string
	}{
		{"refused", 403, claim, "", "claim request returned HTTP 403"},
		{"redirect", 302, claim, "", "claim request returned HTTP 302"},
		{"invalid XML", 200, "<" + claim + ">", "", "invalid claim response"},
		{"missing token", 200, "<result/>", "", "claim response has no authentication token"},
		{"success", 200, "<result><authentication-token> issued-token </authentication-token></result>", "issued-token", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Query().Get("token") != claim || r.Header.Get("X-Plex-Client-Identifier") != "client-id" {
					t.Error("unexpected claim request")
				}
				if tc.status == http.StatusFound {
					w.Header().Set("Location", "/redirected")
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			prefs := map[string]string{"ProcessedMachineIdentifier": "client-id"}
			err := claimIfNeeded(t.Context(), server.URL, prefs)
			token := prefs["PlexOnlineToken"]
			if token != tc.wantToken || (err != nil) != (tc.wantError != "") || (err != nil && err.Error() != tc.wantError) {
				t.Errorf("token %q, error %v", token, err)
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := claimIfNeeded(ctx, claimEndpoint, map[string]string{})
	if err == nil || strings.Contains(err.Error(), claim) {
		t.Fatalf("unsafe transport diagnostic: %v", err)
	}
}

func TestClaimSkipsFileWhenAlreadyClaimed(t *testing.T) {
	t.Setenv("PLEX_CLAIM", "")
	t.Setenv("PLEX_CLAIM_TOKEN", "")
	t.Setenv("PLEX_CLAIM_FILE", filepath.Join(t.TempDir(), "missing"))
	if err := claimIfNeeded(t.Context(), claimEndpoint, map[string]string{"PlexOnlineToken": "existing"}); err != nil {
		t.Fatal(err)
	}
	if err := claimIfNeeded(t.Context(), claimEndpoint, map[string]string{}); err == nil || err.Error() != "could not read PLEX_CLAIM_FILE" {
		t.Fatalf("expected missing claim file error for unclaimed server, got %v", err)
	}
}

func TestInvalidOverridePreservesPreferences(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PLEX_MEDIA_SERVER_APPLICATION_SUPPORT_DIR", dir)
	pms := filepath.Join(dir, "Plex Media Server")
	if err := os.Mkdir(pms, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(pms, "Preferences.xml")
	const original = "<?xml version=\"1.0\"?>\n<Preferences/>\n"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, value := range []string{"Bad Key=secret", "xmlns=secret", "prefix:key=secret", "secret", "=secret", "Key=secret\x01", "Key=secret\xff"} {
		t.Setenv("PLEX_PREFERENCE_1", value)
		err := configurePlex(t.Context())
		if err == nil || !strings.Contains(err.Error(), "PLEX_PREFERENCE_1") || strings.Contains(err.Error(), "secret") {
			t.Fatalf("unexpected validation error: %v", err)
		}
		data, err := os.ReadFile(path)
		if err != nil || string(data) != original {
			t.Fatalf("original preferences changed: %v", err)
		}
	}
}

func TestLoadPreferences(t *testing.T) {
	path := filepath.Join(t.TempDir(), "Preferences.xml")
	if prefs, err := loadPreferences(path); err != nil || len(prefs) != 0 {
		t.Fatalf("missing file: %v, %v", prefs, err)
	}
	for _, input := range []string{
		"", "  ", "<Preferences><Existing/></Preferences>", "<Preferences/>junk",
		"<Preferences/><Preferences/>", "<Preferences>", "<Preferences Key='a' Key='b'/>",
		"<Preferences xmlns:p='urn:test' p:key='x'/>", "<Preferences xmlns='urn:test'/>",
	} {
		if err := os.WriteFile(path, []byte(input), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := loadPreferences(path); err == nil {
			t.Errorf("accepted unexpected XML %q", input)
		}
	}
}

func TestPurgeCodecs(t *testing.T) {
	dir := t.TempDir()
	cache := filepath.Join(dir, "Codecs")
	target := t.TempDir()
	marker := filepath.Join(target, "keep")
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, cache); err != nil {
		t.Fatal(err)
	}
	if err := purgeCodecs(cache); err == nil {
		t.Fatal("purge accepted symlinked cache")
	}
	if err := os.Remove(cache); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(cache, 0o700); err != nil {
		t.Fatal(err)
	}
	deviceID := filepath.Join(cache, ".device-id")
	if err := os.WriteFile(deviceID, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(cache, "old-codec")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := purgeCodecs(cache); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{marker, deviceID} {
		if _, err := os.Stat(path); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Fatalf("expected stale codec removal: %v", err)
	}
}

func TestOverrideOrderAndNoOpWrite(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PLEX_MEDIA_SERVER_APPLICATION_SUPPORT_DIR", dir)
	t.Setenv("PLEX_CLAIM_TOKEN", "")
	t.Setenv("PLEX_CLAIM", "")
	t.Setenv("PLEX_CLAIM_FILE", "")
	t.Setenv("PLEX_PREFERENCE_A", "customConnections=first")
	t.Setenv("PLEX_PREFERENCE_A0", "customConnections=last")
	t.Setenv("ADVERTISE_IP", "from-advertise")
	if err := configurePlex(t.Context()); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "Plex Media Server", "Preferences.xml")
	prefs, err := loadPreferences(path)
	if err != nil || prefs["customConnections"] != "last" || prefs["TranscoderTempDirectory"] != "/transcode" {
		t.Fatalf("unexpected bootstrapped preferences: %v", err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := configurePlex(t.Context()); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("unchanged preferences replaced: %v", err)
	}
}

func TestEnsureIdentity(t *testing.T) {
	prefs := make(map[string]string)
	ensureIdentity(prefs)
	id := prefs["MachineIdentifier"]
	if len(id) != 36 || id[14] != '4' {
		t.Fatalf("unexpected MachineIdentifier: %q", id)
	}
	if !processedID.MatchString(prefs["ProcessedMachineIdentifier"]) {
		t.Fatalf("unexpected ProcessedMachineIdentifier: %q", prefs["ProcessedMachineIdentifier"])
	}

	known := map[string]string{"MachineIdentifier": "test-machine-id"}
	ensureIdentity(known)
	const wantProcessed = "e6c4ce0c2f85be9ae354501cf970dec25e4c7d8f" // sha1("test-machine-id- Plex Media Server")
	if known["ProcessedMachineIdentifier"] != wantProcessed {
		t.Fatalf("ProcessedMachineIdentifier = %q, want %q", known["ProcessedMachineIdentifier"], wantProcessed)
	}
}

func TestResolveClaimTokenPrecedence(t *testing.T) {
	file := filepath.Join(t.TempDir(), "claim")
	if err := os.WriteFile(file, []byte("  from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PLEX_CLAIM_FILE", file)
	t.Setenv("PLEX_CLAIM", "")
	t.Setenv("PLEX_CLAIM_TOKEN", "")
	if got, err := resolveClaimToken(); err != nil || got != "from-file" {
		t.Fatalf("file fallback: got %q, %v", got, err)
	}

	t.Setenv("PLEX_CLAIM", " from-claim ")
	if got, err := resolveClaimToken(); err != nil || got != "from-claim" {
		t.Fatalf("PLEX_CLAIM precedence: got %q, %v", got, err)
	}

	t.Setenv("PLEX_CLAIM_TOKEN", " from-token ")
	if got, err := resolveClaimToken(); err != nil || got != "from-token" {
		t.Fatalf("PLEX_CLAIM_TOKEN precedence: got %q, %v", got, err)
	}
}

func TestIdentityOverridesApplyBeforeClaim(t *testing.T) {
	const (
		machineID     = "test-machine-id"
		wantProcessed = "e6c4ce0c2f85be9ae354501cf970dec25e4c7d8f"
	)

	var gotHeader string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeader = r.Header.Get("X-Plex-Client-Identifier")
		_, _ = w.Write([]byte("<result><authentication-token>issued-token</authentication-token></result>"))
	}))
	defer server.Close()

	dir := t.TempDir()
	t.Setenv("PLEX_MEDIA_SERVER_APPLICATION_SUPPORT_DIR", dir)
	t.Setenv("PLEX_CLAIM_TOKEN", "claim-token")
	t.Setenv("PLEX_PREFERENCE_ID", "MachineIdentifier="+machineID)

	if err := configurePlexWithEndpoint(t.Context(), server.URL); err != nil {
		t.Fatal(err)
	}
	if gotHeader != wantProcessed {
		t.Fatalf("claim X-Plex-Client-Identifier = %q, want %q", gotHeader, wantProcessed)
	}
	prefs, err := loadPreferences(filepath.Join(dir, "Plex Media Server", "Preferences.xml"))
	if err != nil {
		t.Fatal(err)
	}
	if prefs["MachineIdentifier"] != machineID || prefs["ProcessedMachineIdentifier"] != wantProcessed || prefs["PlexOnlineToken"] != "issued-token" {
		t.Fatalf("unexpected saved preferences: %v", prefs)
	}

	// Overriding PlexOnlineToken via PLEX_PREFERENCE_* should skip the claim request.
	gotHeader = ""
	dir2 := t.TempDir()
	t.Setenv("PLEX_MEDIA_SERVER_APPLICATION_SUPPORT_DIR", dir2)
	t.Setenv("PLEX_PREFERENCE_TOKEN", "PlexOnlineToken=preset-token")
	if err := configurePlexWithEndpoint(t.Context(), server.URL); err != nil {
		t.Fatal(err)
	}
	if gotHeader != "" {
		t.Fatalf("expected claim to be skipped when PlexOnlineToken override is set, got header %q", gotHeader)
	}
}
