//go:build e2e

// Package e2e contains end-to-end tests for the tg-spam web UI.
// tests verify that pages load correctly and basic HTMX interactions work.
package e2e

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	baseURL      = "http://localhost:18090"
	testDBPath   = "/tmp/tg-spam-e2e.db"
	testDataPath = "/tmp/tg-spam-e2e-data"
	testPassword = "e2e-test-password"
)

var (
	pw        *playwright.Playwright
	browser   playwright.Browser
	serverCmd *exec.Cmd
)

func TestMain(m *testing.M) {
	// clean old test data
	_ = os.Remove(testDBPath)
	_ = os.RemoveAll(testDataPath)
	_ = os.MkdirAll(testDataPath, 0o755)

	// create minimal sample files required by the app (preset samples)
	if err := os.WriteFile(testDataPath+"/spam-samples.txt", []byte("buy crypto now\nfree money giveaway\n"), 0o644); err != nil {
		fmt.Printf("failed to create spam samples: %v\n", err)
		os.Exit(1)
	}
	if err := os.WriteFile(testDataPath+"/ham-samples.txt", []byte("hello world\nnice to meet you\n"), 0o644); err != nil {
		fmt.Printf("failed to create ham samples: %v\n", err)
		os.Exit(1)
	}

	// build test binary from project root
	build := exec.Command("go", "build", "-o", "/tmp/tg-spam-e2e", "./app")
	build.Dir = ".." // run from project root
	build.Stdout = os.Stdout
	build.Stderr = os.Stderr
	if err := build.Run(); err != nil {
		fmt.Printf("failed to build: %v\n", err)
		os.Exit(1)
	}

	// start server in web-only mode (no telegram token needed). cas.api is
	// blanked so the spam check path does not depend on the external CAS service
	// being reachable, which would otherwise add up to 5s per check and make
	// playwright assertions flaky when the network to api.cas.chat is slow.
	serverCmd = exec.Command("/tmp/tg-spam-e2e",
		"--server.enabled",
		"--server.listen=:18090",
		"--server.auth="+testPassword,
		"--db="+testDBPath,
		"--files.samples="+testDataPath,
		"--files.dynamic="+testDataPath,
		"--cas.api=",
		"--dbg",
	)
	serverCmd.Stdout = os.Stdout
	serverCmd.Stderr = os.Stderr
	if err := serverCmd.Start(); err != nil {
		fmt.Printf("failed to start server: %v\n", err)
		os.Exit(1)
	}

	// wait for server readiness
	if err := waitForServer(baseURL+"/ping", 30*time.Second); err != nil {
		fmt.Printf("server not ready: %v\n", err)
		_ = serverCmd.Process.Kill()
		os.Exit(1)
	}

	// install playwright browsers
	if err := playwright.Install(&playwright.RunOptions{
		Browsers: []string{"chromium"},
	}); err != nil {
		fmt.Printf("failed to install playwright: %v\n", err)
		_ = serverCmd.Process.Kill()
		os.Exit(1)
	}

	// start playwright
	var err error
	pw, err = playwright.Run()
	if err != nil {
		fmt.Printf("failed to start playwright: %v\n", err)
		_ = serverCmd.Process.Kill()
		os.Exit(1)
	}

	// launch browser once (reused across all tests via contexts)
	headless := os.Getenv("E2E_HEADLESS") != "false"
	var slowMo float64
	if !headless {
		slowMo = 50 // slow down visible browser for easier observation
	}
	browser, err = pw.Chromium.Launch(playwright.BrowserTypeLaunchOptions{
		Headless: new(headless),
		SlowMo:   new(slowMo),
	})
	if err != nil {
		fmt.Printf("failed to launch browser: %v\n", err)
		_ = pw.Stop()
		_ = serverCmd.Process.Kill()
		os.Exit(1)
	}

	// run tests
	code := m.Run()

	// cleanup
	_ = browser.Close()
	_ = pw.Stop()
	_ = serverCmd.Process.Kill()
	_ = os.Remove(testDBPath)
	_ = os.RemoveAll("/tmp/tg-spam-e2e-data")

	os.Exit(code)
}

func waitForServer(url string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		resp, err := http.Get(url) //nolint:gosec // test url
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("server not ready after %v", timeout)
}

// newPage creates a new browser page with authentication.
// each test gets isolated browser context with fresh cookies.
func newPage(t *testing.T) playwright.Page {
	t.Helper()
	ctx, err := browser.NewContext(playwright.BrowserNewContextOptions{
		HttpCredentials: &playwright.HttpCredentials{
			Username: "tg-spam",
			Password: testPassword,
		},
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = ctx.Close() })

	page, err := ctx.NewPage()
	require.NoError(t, err)
	return page
}

// reloadSettings replaces the server's in-memory settings with the stored ones, so a later page
// render shows what the database kept rather than what the save left in memory
func reloadSettings(t *testing.T, ctx playwright.BrowserContext, url string) {
	t.Helper()
	resp, err := ctx.Request().Post(url + "/config/reload")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.Status(), "config reload failed")
}

// waitVisible waits for locator to become visible
func waitVisible(t *testing.T, loc playwright.Locator) {
	t.Helper()
	require.NoError(t, loc.WaitFor(playwright.LocatorWaitForOptions{
		State: playwright.WaitForSelectorStateVisible,
	}))
}

// --- page load tests ---

func TestChecker_PageLoads(t *testing.T) {
	page := newPage(t)
	_, err := page.Goto(baseURL)
	require.NoError(t, err)

	// verify page title
	title, err := page.Title()
	require.NoError(t, err)
	assert.Contains(t, title, "Checker")
	assert.Contains(t, title, "TG-Spam")

	// verify main elements
	waitVisible(t, page.Locator("h2:has-text('Message Checker')"))
	waitVisible(t, page.Locator("textarea[name='msg']"))
	waitVisible(t, page.Locator("button[type='submit']:has-text('Check')"))
}

func TestManageSamples_PageLoads(t *testing.T) {
	page := newPage(t)
	_, err := page.Goto(baseURL + "/manage_samples")
	require.NoError(t, err)

	title, err := page.Title()
	require.NoError(t, err)
	assert.Contains(t, title, "Manage Samples")

	// verify both spam and ham sections exist
	waitVisible(t, page.Locator("h2:has-text('Manage Samples')"))
	waitVisible(t, page.Locator("button:has-text('Add Spam')"))
	waitVisible(t, page.Locator("button:has-text('Add Ham')"))
}

func TestManageUsers_PageLoads(t *testing.T) {
	page := newPage(t)
	_, err := page.Goto(baseURL + "/manage_users")
	require.NoError(t, err)

	title, err := page.Title()
	require.NoError(t, err)
	assert.Contains(t, title, "Manage Users")

	waitVisible(t, page.Locator("h2:has-text('Manage Approved Users')"))
	waitVisible(t, page.Locator("input[name='user_id']"))
	waitVisible(t, page.Locator("input[name='user_name']"))
	waitVisible(t, page.Locator("button:has-text('Add to Approved Users')"))
}

func TestManageDictionary_PageLoads(t *testing.T) {
	page := newPage(t)
	_, err := page.Goto(baseURL + "/manage_dictionary")
	require.NoError(t, err)

	title, err := page.Title()
	require.NoError(t, err)
	assert.Contains(t, title, "Manage Dictionary")

	waitVisible(t, page.Locator("h2:has-text('Manage Dictionary')"))
}

func TestDetectedSpam_PageLoads(t *testing.T) {
	page := newPage(t)
	_, err := page.Goto(baseURL + "/detected_spam")
	require.NoError(t, err)

	title, err := page.Title()
	require.NoError(t, err)
	assert.Contains(t, title, "Detected Spam")
}

func TestSettings_PageLoads(t *testing.T) {
	page := newPage(t)
	_, err := page.Goto(baseURL + "/list_settings")
	require.NoError(t, err)

	title, err := page.Title()
	require.NoError(t, err)
	assert.Contains(t, title, "Settings")
}

func TestSettings_WarnAutoBanPersists(t *testing.T) {
	const (
		warnPort       = 18091
		warnDBPath     = "/tmp/tg-spam-e2e-warn.db"
		warnDataPath   = "/tmp/tg-spam-e2e-warn-data"
		warnPassword   = "e2e-warn-password"
		warnUser       = "tg-spam"
		warnThreshold  = "5"
		warnWindowText = "168h0m0s"
		spamTTLText    = "5m0s"
	)
	warnURL := fmt.Sprintf("http://localhost:%d", warnPort)

	// clean any leftover state from a prior run
	_ = os.Remove(warnDBPath)
	_ = os.RemoveAll(warnDataPath)
	require.NoError(t, os.MkdirAll(warnDataPath, 0o755))
	require.NoError(t, os.WriteFile(warnDataPath+"/spam-samples.txt", []byte("buy crypto now\n"), 0o644))
	require.NoError(t, os.WriteFile(warnDataPath+"/ham-samples.txt", []byte("hello world\n"), 0o644))

	// confdb mode requires settings to already exist in the DB; bootstrap them
	// by running save-config first against the same DB with server enabled (so
	// the validate step accepts the absence of telegram credentials and the
	// process runs in web-only mode at startup)
	saveCmd := exec.Command("/tmp/tg-spam-e2e",
		"save-config",
		"--db="+warnDBPath,
		"--files.samples="+warnDataPath,
		"--files.dynamic="+warnDataPath,
		"--server.enabled",
		fmt.Sprintf("--server.listen=:%d", warnPort),
		"--server.auth="+warnPassword,
	)
	saveCmd.Stdout = os.Stdout
	saveCmd.Stderr = os.Stderr
	require.NoError(t, saveCmd.Run(), "failed to bootstrap settings via save-config")

	cmd := exec.Command("/tmp/tg-spam-e2e",
		"--server.enabled",
		fmt.Sprintf("--server.listen=:%d", warnPort),
		"--server.auth="+warnPassword,
		"--db="+warnDBPath,
		"--files.samples="+warnDataPath,
		"--files.dynamic="+warnDataPath,
		"--confdb",
		"--dbg",
	)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	require.NoError(t, cmd.Start())
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
		_ = os.Remove(warnDBPath)
		_ = os.RemoveAll(warnDataPath)
	})

	require.NoError(t, waitForServer(warnURL+"/ping", 30*time.Second))

	ctx, err := browser.NewContext(playwright.BrowserNewContextOptions{
		HttpCredentials: &playwright.HttpCredentials{
			Username: warnUser,
			Password: warnPassword,
		},
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = ctx.Close() })

	page, err := ctx.NewPage()
	require.NoError(t, err)

	_, err = page.Goto(warnURL + "/list_settings")
	require.NoError(t, err)

	// switch to the Bot Behavior tab where the warn auto-ban inputs live
	require.NoError(t, page.Locator("#behavior-tab").Click())
	waitVisible(t, page.Locator("#warnThreshold"))
	waitVisible(t, page.Locator("#warnWindow"))

	// verify defaults rendered (threshold defaults to 0, window defaults to 720h)
	defaultThreshold, err := page.Locator("#warnThreshold").InputValue()
	require.NoError(t, err)
	assert.Equal(t, "0", defaultThreshold)
	defaultWindow, err := page.Locator("#warnWindow").InputValue()
	require.NoError(t, err)
	assert.Equal(t, "720h0m0s", defaultWindow)
	// spam reply ttl lives on the same tab and defaults to 0s (keep the reply)
	defaultSpamTTL, err := page.Locator("#messageSpamTTL").InputValue()
	require.NoError(t, err)
	assert.Equal(t, "0s", defaultSpamTTL)

	// change values and save
	require.NoError(t, page.Locator("#warnThreshold").Fill(warnThreshold))
	require.NoError(t, page.Locator("#warnWindow").Fill(warnWindowText))
	require.NoError(t, page.Locator("#messageSpamTTL").Fill(spamTTLText))
	require.NoError(t, page.Locator("button[type='submit']:has-text('Save Changes')").Click())

	// wait for the save success alert
	assert.Eventually(t, func() bool {
		text, e := page.Locator("#update-result").TextContent()
		return e == nil && contains(text, "Configuration updated successfully")
	}, 5*time.Second, 100*time.Millisecond)

	// reload the page and verify the values persisted
	reloadSettings(t, ctx, warnURL)
	_, err = page.Goto(warnURL + "/list_settings")
	require.NoError(t, err)
	require.NoError(t, page.Locator("#behavior-tab").Click())
	waitVisible(t, page.Locator("#warnThreshold"))

	got, err := page.Locator("#warnThreshold").InputValue()
	require.NoError(t, err)
	assert.Equal(t, warnThreshold, got)
	got, err = page.Locator("#warnWindow").InputValue()
	require.NoError(t, err)
	assert.Equal(t, warnWindowText, got)
	got, err = page.Locator("#messageSpamTTL").InputValue()
	require.NoError(t, err)
	assert.Equal(t, spamTTLText, got)
}

func TestSettings_MaxShortMsgCountPersists(t *testing.T) {
	const (
		port              = 18092
		dbPath            = "/tmp/tg-spam-e2e-maxshort.db"
		dataPath          = "/tmp/tg-spam-e2e-maxshort-data"
		password          = "e2e-maxshort-password"
		user              = "tg-spam"
		maxShortMsgCount  = "4"
		firstMessagesText = "2"
	)
	settingsURL := fmt.Sprintf("http://localhost:%d", port)

	// clean any leftover state from a prior run
	_ = os.Remove(dbPath)
	_ = os.RemoveAll(dataPath)
	require.NoError(t, os.MkdirAll(dataPath, 0o755))
	require.NoError(t, os.WriteFile(dataPath+"/spam-samples.txt", []byte("buy crypto now\n"), 0o644))
	require.NoError(t, os.WriteFile(dataPath+"/ham-samples.txt", []byte("hello world\n"), 0o644))

	// confdb mode requires settings to already exist in the DB; bootstrap them
	// by running save-config first against the same DB with server enabled.
	saveCmd := exec.Command("/tmp/tg-spam-e2e",
		"save-config",
		"--db="+dbPath,
		"--files.samples="+dataPath,
		"--files.dynamic="+dataPath,
		"--server.enabled",
		fmt.Sprintf("--server.listen=:%d", port),
		"--server.auth="+password,
	)
	saveCmd.Stdout = os.Stdout
	saveCmd.Stderr = os.Stderr
	require.NoError(t, saveCmd.Run(), "failed to bootstrap settings via save-config")

	cmd := exec.Command("/tmp/tg-spam-e2e",
		"--server.enabled",
		fmt.Sprintf("--server.listen=:%d", port),
		"--server.auth="+password,
		"--db="+dbPath,
		"--files.samples="+dataPath,
		"--files.dynamic="+dataPath,
		"--confdb",
		"--dbg",
	)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	require.NoError(t, cmd.Start())
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
		_ = os.Remove(dbPath)
		_ = os.RemoveAll(dataPath)
	})

	require.NoError(t, waitForServer(settingsURL+"/ping", 30*time.Second))

	ctx, err := browser.NewContext(playwright.BrowserNewContextOptions{
		HttpCredentials: &playwright.HttpCredentials{
			Username: user,
			Password: password,
		},
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = ctx.Close() })

	page, err := ctx.NewPage()
	require.NoError(t, err)

	_, err = page.Goto(settingsURL + "/list_settings")
	require.NoError(t, err)

	waitVisible(t, page.Locator("#maxShortMsgCount"))
	waitVisible(t, page.Locator("#firstMessagesCount"))

	// verify default rendered (0=disabled)
	defaultMax, err := page.Locator("#maxShortMsgCount").InputValue()
	require.NoError(t, err)
	assert.Equal(t, "0", defaultMax)

	// fill new values and save; firstMessagesCount must be > 0 for the feature
	// to be effective, mirroring the startup validation rule
	require.NoError(t, page.Locator("#maxShortMsgCount").Fill(maxShortMsgCount))
	require.NoError(t, page.Locator("#firstMessagesCount").Fill(firstMessagesText))
	require.NoError(t, page.Locator("button[type='submit']:has-text('Save Changes')").Click())

	// wait for the save success alert
	assert.Eventually(t, func() bool {
		text, e := page.Locator("#update-result").TextContent()
		return e == nil && contains(text, "Configuration updated successfully")
	}, 5*time.Second, 100*time.Millisecond)

	// reload the page and verify the value persisted
	reloadSettings(t, ctx, settingsURL)
	_, err = page.Goto(settingsURL + "/list_settings")
	require.NoError(t, err)
	waitVisible(t, page.Locator("#maxShortMsgCount"))

	got, err := page.Locator("#maxShortMsgCount").InputValue()
	require.NoError(t, err)
	assert.Equal(t, maxShortMsgCount, got)
	got, err = page.Locator("#firstMessagesCount").InputValue()
	require.NoError(t, err)
	assert.Equal(t, firstMessagesText, got)
}

func TestSettings_MentionOnlyPersists(t *testing.T) {
	const (
		port     = 18093
		dbPath   = "/tmp/tg-spam-e2e-mentiononly.db"
		dataPath = "/tmp/tg-spam-e2e-mentiononly-data"
		password = "e2e-mentiononly-password"
		user     = "tg-spam"
	)
	settingsURL := fmt.Sprintf("http://localhost:%d", port)

	// clean any leftover state from a prior run
	_ = os.Remove(dbPath)
	_ = os.RemoveAll(dataPath)
	require.NoError(t, os.MkdirAll(dataPath, 0o755))
	require.NoError(t, os.WriteFile(dataPath+"/spam-samples.txt", []byte("buy crypto now\n"), 0o644))
	require.NoError(t, os.WriteFile(dataPath+"/ham-samples.txt", []byte("hello world\n"), 0o644))

	// confdb mode requires settings to already exist in the DB; bootstrap them
	// by running save-config first against the same DB with server enabled.
	saveCmd := exec.Command("/tmp/tg-spam-e2e",
		"save-config",
		"--db="+dbPath,
		"--files.samples="+dataPath,
		"--files.dynamic="+dataPath,
		"--server.enabled",
		fmt.Sprintf("--server.listen=:%d", port),
		"--server.auth="+password,
	)
	saveCmd.Stdout = os.Stdout
	saveCmd.Stderr = os.Stderr
	require.NoError(t, saveCmd.Run(), "failed to bootstrap settings via save-config")

	cmd := exec.Command("/tmp/tg-spam-e2e",
		"--server.enabled",
		fmt.Sprintf("--server.listen=:%d", port),
		"--server.auth="+password,
		"--db="+dbPath,
		"--files.samples="+dataPath,
		"--files.dynamic="+dataPath,
		"--confdb",
		"--dbg",
	)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	require.NoError(t, cmd.Start())
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
		_ = os.Remove(dbPath)
		_ = os.RemoveAll(dataPath)
	})

	require.NoError(t, waitForServer(settingsURL+"/ping", 30*time.Second))

	ctx, err := browser.NewContext(playwright.BrowserNewContextOptions{
		HttpCredentials: &playwright.HttpCredentials{
			Username: user,
			Password: password,
		},
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = ctx.Close() })

	page, err := ctx.NewPage()
	require.NoError(t, err)

	_, err = page.Goto(settingsURL + "/list_settings")
	require.NoError(t, err)

	// switch to the Meta Checks tab where the mention-only toggle lives
	require.NoError(t, page.Locator("#meta-checks-tab").Click())
	waitVisible(t, page.Locator("#metaMentionOnly"))

	// verify default rendered (unchecked)
	checked, err := page.Locator("#metaMentionOnly").IsChecked()
	require.NoError(t, err)
	assert.False(t, checked, "mention-only must be unchecked by default")

	// enable the meta master toggle, mention-only, document-only, external-reply and sticker, then save
	require.NoError(t, page.Locator("#metaEnabled").Check())
	require.NoError(t, page.Locator("#metaMentionOnly").Check())
	require.NoError(t, page.Locator("#metaDocumentOnly").Check())
	require.NoError(t, page.Locator("#metaExternalReply").Check())
	require.NoError(t, page.Locator("#metaSticker").Check())
	require.NoError(t, page.Locator("#metaImageTextLen").Fill("40"))
	require.NoError(t, page.Locator("button[type='submit']:has-text('Save Changes')").Click())

	// wait for the save success alert
	assert.Eventually(t, func() bool {
		text, e := page.Locator("#update-result").TextContent()
		return e == nil && contains(text, "Configuration updated successfully")
	}, 5*time.Second, 100*time.Millisecond)

	// reload the page and verify the toggle persisted
	reloadSettings(t, ctx, settingsURL)
	_, err = page.Goto(settingsURL + "/list_settings")
	require.NoError(t, err)
	require.NoError(t, page.Locator("#meta-checks-tab").Click())
	waitVisible(t, page.Locator("#metaMentionOnly"))

	got, err := page.Locator("#metaMentionOnly").IsChecked()
	require.NoError(t, err)
	assert.True(t, got, "mention-only must stay checked after reload")

	gotDocumentsOnly, err := page.Locator("#metaDocumentOnly").IsChecked()
	require.NoError(t, err)
	assert.True(t, gotDocumentsOnly, "document-only must stay checked after reload")

	gotExternalReply, err := page.Locator("#metaExternalReply").IsChecked()
	require.NoError(t, err)
	assert.True(t, gotExternalReply, "external-reply must stay checked after reload")

	gotSticker, err := page.Locator("#metaSticker").IsChecked()
	require.NoError(t, err)
	assert.True(t, gotSticker, "sticker must stay checked after reload")

	gotImageTextLen, err := page.Locator("#metaImageTextLen").InputValue()
	require.NoError(t, err)
	assert.Equal(t, "40", gotImageTextLen, "image-text-len must persist after reload")

	// jev fields round-trip through the same save and reload
	require.NoError(t, page.Locator("#jev-tab").Click())
	waitVisible(t, page.Locator("#jevVeto"))

	require.NoError(t, page.Locator("#jevVeto").Check())
	require.NoError(t, page.Locator("#jevCheckShortMessages").Check())
	require.NoError(t, page.Locator("#jevHistorySize").Fill("7"))
	require.NoError(t, page.Locator("#jevThreshold").Fill("0.305")) // finer than any step constraint would allow
	require.NoError(t, page.Locator("#jevMaxSymbolsRequest").Fill("5000"))
	require.NoError(t, page.Locator("#jevRetryCount").Fill("2"))
	require.NoError(t, page.Locator("#jevModel").Fill("jev-1.13.0"))
	require.NoError(t, page.Locator("#jevQuestion").Fill("Is `message` spam?"))
	require.NoError(t, page.Locator("#jevCriteriaSpam").Fill("promotes or advertises"))
	require.NoError(t, page.Locator("#jevCriteriaHam").Fill("ordinary conversation"))
	require.NoError(t, page.Locator("button[type='submit']:has-text('Save Changes')").Click())

	assert.Eventually(t, func() bool {
		text, e := page.Locator("#update-result").TextContent()
		return e == nil && contains(text, "Configuration updated successfully")
	}, 5*time.Second, 100*time.Millisecond)

	reloadSettings(t, ctx, settingsURL)
	_, err = page.Goto(settingsURL + "/list_settings")
	require.NoError(t, err)
	require.NoError(t, page.Locator("#jev-tab").Click())
	waitVisible(t, page.Locator("#jevVeto"))

	gotJevVeto, err := page.Locator("#jevVeto").IsChecked()
	require.NoError(t, err)
	assert.True(t, gotJevVeto, "jev veto must stay checked after reload")

	gotJevShort, err := page.Locator("#jevCheckShortMessages").IsChecked()
	require.NoError(t, err)
	assert.True(t, gotJevShort, "jev check-short-messages must stay checked after reload")

	for _, tc := range []struct{ selector, want string }{
		{"#jevHistorySize", "7"},
		{"#jevThreshold", "0.305"},
		{"#jevMaxSymbolsRequest", "5000"},
		{"#jevRetryCount", "2"},
		{"#jevModel", "jev-1.13.0"},
		{"#jevQuestion", "Is `message` spam?"},
		{"#jevCriteriaSpam", "promotes or advertises"},
		{"#jevCriteriaHam", "ordinary conversation"},
	} {
		got, e := page.Locator(tc.selector).InputValue()
		require.NoError(t, e)
		assert.Equal(t, tc.want, got, "%s must persist after reload", tc.selector)
	}

	// the gibberish threshold is rejected together with jev history, so it round-trips in a second save
	require.NoError(t, page.Locator("#jevHistorySize").Fill("0"))
	require.NoError(t, page.Locator("#jevGibberishThreshold").Fill("0.55"))
	require.NoError(t, page.Locator("button[type='submit']:has-text('Save Changes')").Click())
	assert.Eventually(t, func() bool {
		text, e := page.Locator("#update-result").TextContent()
		return e == nil && contains(text, "Configuration updated successfully")
	}, 5*time.Second, 100*time.Millisecond)

	reloadSettings(t, ctx, settingsURL)
	_, err = page.Goto(settingsURL + "/list_settings")
	require.NoError(t, err)
	require.NoError(t, page.Locator("#jev-tab").Click())
	waitVisible(t, page.Locator("#jevGibberishThreshold"))
	gotGibberish, err := page.Locator("#jevGibberishThreshold").InputValue()
	require.NoError(t, err)
	assert.Equal(t, "0.55", gotGibberish, "gibberish threshold must persist after reload")
	gotHistory, err := page.Locator("#jevHistorySize").InputValue()
	require.NoError(t, err)
	assert.Equal(t, "0", gotHistory)
}

func TestSettings_AdminNoLinksPersists(t *testing.T) {
	const (
		port     = 18095
		dbPath   = "/tmp/tg-spam-e2e-adminnolinks.db"
		dataPath = "/tmp/tg-spam-e2e-adminnolinks-data"
		password = "e2e-adminnolinks-password"
		user     = "tg-spam"
	)
	settingsURL := fmt.Sprintf("http://localhost:%d", port)

	_ = os.Remove(dbPath)
	_ = os.RemoveAll(dataPath)
	require.NoError(t, os.MkdirAll(dataPath, 0o755))
	require.NoError(t, os.WriteFile(dataPath+"/spam-samples.txt", []byte("buy crypto now\n"), 0o644))
	require.NoError(t, os.WriteFile(dataPath+"/ham-samples.txt", []byte("hello world\n"), 0o644))

	saveCmd := exec.Command("/tmp/tg-spam-e2e",
		"save-config",
		"--db="+dbPath,
		"--files.samples="+dataPath,
		"--files.dynamic="+dataPath,
		"--server.enabled",
		fmt.Sprintf("--server.listen=:%d", port),
		"--server.auth="+password,
	)
	saveCmd.Stdout = os.Stdout
	saveCmd.Stderr = os.Stderr
	require.NoError(t, saveCmd.Run(), "failed to bootstrap settings via save-config")

	cmd := exec.Command("/tmp/tg-spam-e2e",
		"--server.enabled",
		fmt.Sprintf("--server.listen=:%d", port),
		"--server.auth="+password,
		"--db="+dbPath,
		"--files.samples="+dataPath,
		"--files.dynamic="+dataPath,
		"--confdb",
		"--dbg",
	)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	require.NoError(t, cmd.Start())
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
		_ = os.Remove(dbPath)
		_ = os.RemoveAll(dataPath)
	})

	require.NoError(t, waitForServer(settingsURL+"/ping", 30*time.Second))

	ctx, err := browser.NewContext(playwright.BrowserNewContextOptions{
		HttpCredentials: &playwright.HttpCredentials{Username: user, Password: password},
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = ctx.Close() })

	page, err := ctx.NewPage()
	require.NoError(t, err)

	openBehavior := func() {
		_, e := page.Goto(settingsURL + "/list_settings")
		require.NoError(t, e)
		require.NoError(t, page.Locator("#behavior-tab").Click())
		waitVisible(t, page.Locator("#adminNoLinks"))
	}
	save := func() {
		require.NoError(t, page.Locator("button[type='submit']:has-text('Save Changes')").Click())
		assert.Eventually(t, func() bool {
			text, e := page.Locator("#update-result").TextContent()
			return e == nil && contains(text, "Configuration updated successfully")
		}, 5*time.Second, 100*time.Millisecond)
		reloadSettings(t, ctx, settingsURL)
	}

	openBehavior()
	checked, err := page.Locator("#adminNoLinks").IsChecked()
	require.NoError(t, err)
	assert.False(t, checked, "no-links must be unchecked by default")

	require.NoError(t, page.Locator("#adminNoLinks").Check())
	save()
	openBehavior()
	checked, err = page.Locator("#adminNoLinks").IsChecked()
	require.NoError(t, err)
	assert.True(t, checked, "no-links must stay checked after reload")

	require.NoError(t, page.Locator("#adminNoLinks").Uncheck())
	save()
	openBehavior()
	checked, err = page.Locator("#adminNoLinks").IsChecked()
	require.NoError(t, err)
	assert.False(t, checked, "no-links must stay unchecked after reload")
}

func TestSettings_ProhibitedLangsPersists(t *testing.T) {
	const (
		port               = 18094
		dbPath             = "/tmp/tg-spam-e2e-prohibitedlangs.db"
		dataPath           = "/tmp/tg-spam-e2e-prohibitedlangs-data"
		password           = "e2e-prohibitedlangs-password"
		user               = "tg-spam"
		prohibitedLangs    = "chinese, cyrillic"
		prohibitedLangsMin = "5"
	)
	settingsURL := fmt.Sprintf("http://localhost:%d", port)

	// clean any leftover state from a prior run
	_ = os.Remove(dbPath)
	_ = os.RemoveAll(dataPath)
	require.NoError(t, os.MkdirAll(dataPath, 0o755))
	require.NoError(t, os.WriteFile(dataPath+"/spam-samples.txt", []byte("buy crypto now\n"), 0o644))
	require.NoError(t, os.WriteFile(dataPath+"/ham-samples.txt", []byte("hello world\n"), 0o644))

	// confdb mode requires settings to already exist in the DB; bootstrap them
	// by running save-config first against the same DB with server enabled.
	saveCmd := exec.Command("/tmp/tg-spam-e2e",
		"save-config",
		"--db="+dbPath,
		"--files.samples="+dataPath,
		"--files.dynamic="+dataPath,
		"--server.enabled",
		fmt.Sprintf("--server.listen=:%d", port),
		"--server.auth="+password,
	)
	saveCmd.Stdout = os.Stdout
	saveCmd.Stderr = os.Stderr
	require.NoError(t, saveCmd.Run(), "failed to bootstrap settings via save-config")

	cmd := exec.Command("/tmp/tg-spam-e2e",
		"--server.enabled",
		fmt.Sprintf("--server.listen=:%d", port),
		"--server.auth="+password,
		"--db="+dbPath,
		"--files.samples="+dataPath,
		"--files.dynamic="+dataPath,
		"--confdb",
		"--dbg",
	)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	require.NoError(t, cmd.Start())
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
		_ = os.Remove(dbPath)
		_ = os.RemoveAll(dataPath)
	})

	require.NoError(t, waitForServer(settingsURL+"/ping", 30*time.Second))

	ctx, err := browser.NewContext(playwright.BrowserNewContextOptions{
		HttpCredentials: &playwright.HttpCredentials{
			Username: user,
			Password: password,
		},
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = ctx.Close() })

	page, err := ctx.NewPage()
	require.NoError(t, err)

	_, err = page.Goto(settingsURL + "/list_settings")
	require.NoError(t, err)

	waitVisible(t, page.Locator("#prohibitedLangs"))
	waitVisible(t, page.Locator("#prohibitedLangsMin"))

	// verify defaults rendered (empty list disables, min defaults to 3)
	defaultLangs, err := page.Locator("#prohibitedLangs").InputValue()
	require.NoError(t, err)
	assert.Empty(t, defaultLangs)
	defaultMin, err := page.Locator("#prohibitedLangsMin").InputValue()
	require.NoError(t, err)
	assert.Equal(t, "3", defaultMin)

	// fill new values and save
	require.NoError(t, page.Locator("#prohibitedLangs").Fill(prohibitedLangs))
	require.NoError(t, page.Locator("#prohibitedLangsMin").Fill(prohibitedLangsMin))
	require.NoError(t, page.Locator("button[type='submit']:has-text('Save Changes')").Click())

	// wait for the save success alert
	assert.Eventually(t, func() bool {
		text, e := page.Locator("#update-result").TextContent()
		return e == nil && contains(text, "Configuration updated successfully")
	}, 5*time.Second, 100*time.Millisecond)

	// reload the page and verify the values persisted
	reloadSettings(t, ctx, settingsURL)
	_, err = page.Goto(settingsURL + "/list_settings")
	require.NoError(t, err)
	waitVisible(t, page.Locator("#prohibitedLangs"))

	got, err := page.Locator("#prohibitedLangs").InputValue()
	require.NoError(t, err)
	assert.Equal(t, prohibitedLangs, got)
	got, err = page.Locator("#prohibitedLangsMin").InputValue()
	require.NoError(t, err)
	assert.Equal(t, prohibitedLangsMin, got)
}

// --- navigation tests ---

func TestNavbar_NavigationWorks(t *testing.T) {
	page := newPage(t)
	_, err := page.Goto(baseURL)
	require.NoError(t, err)

	// verify navbar is visible
	waitVisible(t, page.Locator(".navbar"))

	// test navigation links
	tests := []struct {
		linkText string
		urlPath  string
	}{
		{"Manage Samples", "/manage_samples"},
		{"Manage Users", "/manage_users"},
		{"Manage Dictionary", "/manage_dictionary"},
		{"Detected Spam", "/detected_spam"},
		{"Settings", "/list_settings"},
		{"Checker", "/"},
	}

	for _, tc := range tests {
		t.Run(tc.linkText, func(t *testing.T) {
			link := page.Locator(fmt.Sprintf(".nav-link:has-text('%s')", tc.linkText))
			require.NoError(t, link.Click())
			require.NoError(t, page.WaitForURL(baseURL+tc.urlPath))
		})
	}
}

// --- spam check tests ---

func TestChecker_CheckEmptyMessage(t *testing.T) {
	page := newPage(t)
	_, err := page.Goto(baseURL)
	require.NoError(t, err)

	// submit empty message
	require.NoError(t, page.Locator("button[type='submit']:has-text('Check')").Click())

	// wait for result - empty message should not be spam
	result := page.Locator("#result .alert")
	waitVisible(t, result)
}

func TestChecker_CheckMessage(t *testing.T) {
	page := newPage(t)
	_, err := page.Goto(baseURL)
	require.NoError(t, err)

	// fill in test message
	require.NoError(t, page.Locator("textarea[name='msg']").Fill("Hello, this is a test message"))
	require.NoError(t, page.Locator("input[name='user_id']").Fill("123456"))

	// submit
	require.NoError(t, page.Locator("button[type='submit']:has-text('Check')").Click())

	// wait for result container with alert-light (outer container)
	result := page.Locator("#result .alert-light")
	waitVisible(t, result)

	// check that result contains either "Spam detected" or "No spam detected"
	text, err := result.TextContent()
	require.NoError(t, err)
	assert.True(t, contains(text, "spam"), "result should mention spam status")
}

// --- samples management tests ---

func TestManageSamples_AddSpam(t *testing.T) {
	page := newPage(t)
	_, err := page.Goto(baseURL + "/manage_samples")
	require.NoError(t, err)

	// add spam sample
	sampleText := "e2e test spam sample " + time.Now().Format("150405")
	require.NoError(t, page.Locator("textarea[placeholder='Enter spam sample']").Fill(sampleText))
	require.NoError(t, page.Locator("button:has-text('Add Spam')").Click())

	// verify sample appears in list
	assert.Eventually(t, func() bool {
		text, e := page.Locator("#spam-samples-list").First().TextContent()
		return e == nil && contains(text, sampleText)
	}, 5*time.Second, 100*time.Millisecond)
}

func TestManageSamples_AddHam(t *testing.T) {
	page := newPage(t)
	_, err := page.Goto(baseURL + "/manage_samples")
	require.NoError(t, err)

	// add ham sample
	sampleText := "e2e test ham sample " + time.Now().Format("150405")
	require.NoError(t, page.Locator("textarea[placeholder='Enter ham sample']").Fill(sampleText))
	require.NoError(t, page.Locator("button:has-text('Add Ham')").Click())

	// verify sample appears in list
	assert.Eventually(t, func() bool {
		text, e := page.Locator("#ham-samples-list").First().TextContent()
		return e == nil && contains(text, sampleText)
	}, 5*time.Second, 100*time.Millisecond)
}

// --- users management tests ---

func TestManageUsers_AddAndDeleteUser(t *testing.T) {
	page := newPage(t)
	_, err := page.Goto(baseURL + "/manage_users")
	require.NoError(t, err)

	// add approved user
	userID := time.Now().Format("150405")
	userName := "e2e_test_user_" + userID
	require.NoError(t, page.Locator("input[name='user_id']").Fill(userID))
	require.NoError(t, page.Locator("input[name='user_name']").Fill(userName))
	require.NoError(t, page.Locator("button:has-text('Add to Approved Users')").Click())

	// verify user appears in table
	assert.Eventually(t, func() bool {
		text, e := page.Locator("#users-list table").First().TextContent()
		return e == nil && contains(text, userName)
	}, 5*time.Second, 100*time.Millisecond)

	// delete the user - find row with our user and click delete
	deleteBtn := page.Locator(fmt.Sprintf("tr:has-text('%s') button.btn-danger", userName))
	require.NoError(t, deleteBtn.Click())

	// verify user is removed
	assert.Eventually(t, func() bool {
		text, e := page.Locator("#users-list table").First().TextContent()
		return e == nil && !contains(text, userName)
	}, 5*time.Second, 100*time.Millisecond)
}

// --- dictionary management tests ---

func TestManageDictionary_AddStopPhrase(t *testing.T) {
	page := newPage(t)
	_, err := page.Goto(baseURL + "/manage_dictionary")
	require.NoError(t, err)

	// add stop phrase
	phrase := "e2e_stop_phrase_" + time.Now().Format("150405")
	require.NoError(t, page.Locator("textarea[placeholder='Enter stop phrase']").Fill(phrase))
	require.NoError(t, page.Locator("button:has-text('Add Stop Phrase')").Click())

	// verify phrase appears in list
	assert.Eventually(t, func() bool {
		text, e := page.Locator("#stop-phrases-list").First().TextContent()
		return e == nil && contains(text, phrase)
	}, 5*time.Second, 100*time.Millisecond)
}

func TestManageDictionary_AddIgnoredWord(t *testing.T) {
	page := newPage(t)
	_, err := page.Goto(baseURL + "/manage_dictionary")
	require.NoError(t, err)

	// add ignored word
	word := "e2eignored" + time.Now().Format("150405")
	require.NoError(t, page.Locator("textarea[placeholder='Enter ignored word']").Fill(word))
	require.NoError(t, page.Locator("button:has-text('Add Ignored Word')").Click())

	// verify word appears in list
	assert.Eventually(t, func() bool {
		text, e := page.Locator("#ignored-words-list").First().TextContent()
		return e == nil && contains(text, word)
	}, 5*time.Second, 100*time.Millisecond)
}

// --- samples delete tests ---

func TestManageSamples_DeleteSpam(t *testing.T) {
	page := newPage(t)
	_, err := page.Goto(baseURL + "/manage_samples")
	require.NoError(t, err)

	// first add a spam sample
	sampleText := "e2e delete spam " + time.Now().Format("150405")
	require.NoError(t, page.Locator("textarea[placeholder='Enter spam sample']").Fill(sampleText))
	require.NoError(t, page.Locator("button:has-text('Add Spam')").Click())

	// verify it was added
	assert.Eventually(t, func() bool {
		text, e := page.Locator("#spam-samples-list").First().TextContent()
		return e == nil && contains(text, sampleText)
	}, 5*time.Second, 100*time.Millisecond)

	// wait for htmx to finish processing the swapped content; otherwise the
	// new delete form's hx-post may not be bound yet and the click would fall
	// through to a native form submit against the page url
	require.NoError(t, page.WaitForLoadState(playwright.PageWaitForLoadStateOptions{State: playwright.LoadStateNetworkidle}))

	// delete the sample - find row with our sample and click delete
	deleteBtn := page.Locator(fmt.Sprintf("#spam-samples-list li:has-text('%s') button.btn-danger", sampleText))
	require.NoError(t, deleteBtn.Click())

	// verify sample is removed
	assert.Eventually(t, func() bool {
		text, e := page.Locator("#spam-samples-list").First().TextContent()
		return e == nil && !contains(text, sampleText)
	}, 5*time.Second, 100*time.Millisecond)
}

// helper function to check if string contains substring (case insensitive)
func contains(s, substr string) bool {
	return len(s) >= len(substr) && (s == substr || substr == "" ||
		(s != "" && substr != "" && containsIgnoreCase(s, substr)))
}

func containsIgnoreCase(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if equalFoldAt(s, i, substr) {
			return true
		}
	}
	return false
}

func equalFoldAt(s string, i int, substr string) bool {
	for j := 0; j < len(substr); j++ {
		c1, c2 := s[i+j], substr[j]
		if c1 == c2 {
			continue
		}
		if 'A' <= c1 && c1 <= 'Z' {
			c1 += 'a' - 'A'
		}
		if 'A' <= c2 && c2 <= 'Z' {
			c2 += 'a' - 'A'
		}
		if c1 != c2 {
			return false
		}
	}
	return true
}
