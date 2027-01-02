package chrome

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"

	"github.com/go-rod/rod/lib/launcher"
)

// noPreloading is Chrome's "Preload pages" setting, switched off.
const noPreloading = 2

// noLinkPrerender is Chromium's own switch (PreloadingConfig) for holding back
// one kind of preload: the load a <link rel="prerender"> starts, which the
// "Preload pages" setting does not cover.
const noLinkPrerender = `[{"preloading_type":"NoStatePrefetch","preloading_predictor":"LinkRel","holdback":true}]`

// NoPreloading turns page preloading off for a browser that starts from l on
// the profile at userDataDir. A page can ask the browser to load other pages
// ahead of time (speculation rules, <link rel="prerender">). The browser makes
// those requests itself, where no check of the page's requests sees them.
// Other settings in the profile are kept.
func NoPreloading(l *launcher.Launcher, userDataDir string) (*launcher.Launcher, error) {
	if err := noPreloadingSetting(userDataDir); err != nil {
		return nil, err
	}
	return NoPreloadingFlags(l), nil
}

// NoPreloadingFlags is the part of NoPreloading that is a launch flag. The
// held-back load would otherwise still open a connection.
func NoPreloadingFlags(l *launcher.Launcher) *launcher.Launcher {
	return l.Append("enable-features", "PreloadingConfig:preloading_config/"+url.QueryEscape(noLinkPrerender)).
		Append("disable-features", "PrerenderFallbackToPreconnect")
}

// noPreloadingSetting switches Chrome's "Preload pages" setting off in the
// profile's settings file.
func noPreloadingSetting(userDataDir string) error {
	dir := filepath.Join(userDataDir, "Default")
	path := filepath.Join(dir, "Preferences")
	prefs := map[string]any{}
	raw, err := os.ReadFile(path) // #nosec G304 -- a profile dir this server owns
	switch {
	case err == nil:
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber() // large numbers stay as written
		if dec.Decode(&prefs) != nil || prefs == nil {
			prefs = map[string]any{} // unreadable, or "null": Chrome would reset it too
		}
	case !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("chrome: reading the profile's settings: %w", err)
	}
	network, _ := prefs["net"].(map[string]any)
	if network == nil {
		network = map[string]any{}
		prefs["net"] = network
	}
	if n, ok := network["network_prediction_options"].(json.Number); ok && n.String() == fmt.Sprint(noPreloading) {
		return nil
	}
	network["network_prediction_options"] = noPreloading
	out, err := json.Marshal(prefs)
	if err != nil {
		return fmt.Errorf("chrome: writing the profile's settings: %w", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("chrome: writing the profile's settings: %w", err)
	}
	// Written whole or not at all.
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, out, 0o600); err != nil {
		return fmt.Errorf("chrome: writing the profile's settings: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("chrome: writing the profile's settings: %w", err)
	}
	return nil
}
