package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	tbapi "github.com/OvyFlash/telegram-bot-api"
	lgr "github.com/go-pkgz/lgr"
	"github.com/go-pkgz/rest"
	"github.com/jessevdk/go-flags"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/tg-spam/app/bot"
	"github.com/umputun/tg-spam/app/config"
	"github.com/umputun/tg-spam/app/storage"
	"github.com/umputun/tg-spam/app/storage/engine"
	"github.com/umputun/tg-spam/lib/spamcheck"
)

func TestTelegramRequestTimeout(t *testing.T) {
	for _, tt := range []struct {
		name        string
		method      string
		httpTimeout time.Duration
		wantTimeout time.Duration
	}{
		{name: "startup default", method: "getMe", wantTimeout: 30 * time.Second},
		{name: "startup configured", method: "getMe", httpTimeout: 2 * time.Second, wantTimeout: 2 * time.Second},
		{name: "moderation response body", method: "deleteMessage", httpTimeout: 2 * time.Second, wantTimeout: 2 * time.Second},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var startupRequests atomic.Int32
				mux := http.NewServeMux()
				mux.HandleFunc("POST /botTEST/getMe", func(w http.ResponseWriter, r *http.Request) {
					if tt.method == "getMe" && startupRequests.Add(1) == 1 {
						start := time.Now()
						waitForTelegramTimeout(r, tt.wantTimeout+time.Second)
						assert.ErrorIs(t, r.Context().Err(), context.Canceled)
						assert.Equal(t, tt.wantTimeout, time.Since(start))
						return
					}
					_, _ = io.WriteString(w, `{"ok":true,"result":{"id":1,"is_bot":true,"first_name":"test"}}`)
				})
				mux.HandleFunc("POST /botTEST/deleteMessage", func(w http.ResponseWriter, r *http.Request) {
					assert.NoError(t, r.ParseForm())
					_, _ = io.WriteString(w, `{"ok":true,"result":`)
					if err := http.NewResponseController(w).Flush(); err != nil {
						t.Errorf("flush response: %v", err)
						return
					}
					waitForTelegramTimeout(r, tt.wantTimeout+time.Second)
					_, _ = io.WriteString(w, `true}`)
				})
				server := httptest.NewTestServer(t, mux)
				transport := server.Client().Transport
				api, err := newTelegramBot(
					t.Context(), config.TelegramSettings{Token: "TEST", Timeout: tt.httpTimeout}, server.URL+"/bot%s/%s", transport,
				)
				if tt.method == "getMe" {
					require.NoError(t, err)
					assert.Equal(t, int64(1), api.Self.ID)
					assert.EqualValues(t, 2, startupRequests.Load())
				} else {
					require.NoError(t, err)
					start := time.Now()
					_, err = api.Request(tbapi.NewDeleteMessage(-123, 42))
					require.ErrorIs(t, err, context.DeadlineExceeded)
					assert.Equal(t, tt.wantTimeout, time.Since(start))
				}
			})
		})
	}
}

func TestTelegramPollRetriesAfterTimeout(t *testing.T) {
	const token = "123456789:dummy-Telegram-token"
	var logs bytes.Buffer
	previousWriter, previousFlags, previousPrefix := log.Writer(), log.Flags(), log.Prefix()
	t.Cleanup(func() {
		log.SetOutput(previousWriter)
		log.SetFlags(previousFlags)
		log.SetPrefix(previousPrefix)
	})
	lgr.SetupStdLogger(lgr.Out(&logs), lgr.Secret(token))

	synctest.Test(t, func(t *testing.T) {
		var polls atomic.Int32
		mux := http.NewServeMux()
		mux.HandleFunc("POST /bot"+token+"/getMe", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"ok":true,"result":{"id":1,"is_bot":true,"first_name":"test"}}`)
		})
		mux.HandleFunc("POST /bot"+token+"/getUpdates", func(w http.ResponseWriter, r *http.Request) {
			assert.NoError(t, r.ParseForm())
			switch polls.Add(1) {
			case 1:
				waitForTelegramTimeout(r, 4*time.Second)
				_, _ = io.WriteString(w, `{"ok":true,"result":[{"update_id":41}]}`)
			case 2:
				_, _ = io.WriteString(w, `{"ok":true,"result":[{"update_id":42}]}`)
			default:
				waitForTelegramTimeout(r, 4*time.Second)
				_, _ = io.WriteString(w, `{"ok":true,"result":[]}`)
			}
		})
		server := httptest.NewTestServer(t, mux)
		transport := server.Client().Transport
		api, err := newTelegramBot(
			t.Context(), config.TelegramSettings{Token: token, Timeout: 2 * time.Second}, server.URL+"/bot%s/%s", transport,
		)
		require.NoError(t, err)
		updateConfig := tbapi.NewUpdate(0)
		updateConfig.Timeout = 1
		updates := api.GetUpdatesChan(updateConfig)
		defer func() {
			api.StopReceivingUpdates()
			for range updates {
			}
		}()

		select {
		case update := <-updates:
			assert.Equal(t, 42, update.UpdateID)
		case <-time.After(10 * time.Second):
			t.Fatal("no update received after stalled poll")
		}
	})
	assert.Contains(t, logs.String(), "Failed to get updates")
	assert.Contains(t, logs.String(), "getUpdates")
	assert.NotContains(t, logs.String(), token)
}

func waitForTelegramTimeout(r *http.Request, fallback time.Duration) {
	select {
	case <-r.Context().Done():
	case <-time.After(fallback):
	}
}

func TestTelegramLogger_Printf(t *testing.T) {
	tests := []struct {
		name   string
		format string
		args   []any
		want   string
	}{
		{name: "poll failure is a warning", format: "[DEBUG] Failed to get updates (%s), retrying in 3 seconds...",
			args: []any{"timeout"}, want: "[WARN] telegram: Failed to get updates (timeout), retrying in 3 seconds...\n"},
		{name: "request dump stays info", format: "[DEBUG] Endpoint: %s, params: %v", args: []any{"getMe", "map[]"},
			want: "[INFO] telegram: Endpoint: getMe, params: map[]\n"},
		{name: "unlabeled line is info", format: "%s", args: []any{"plain"}, want: "[INFO] telegram: plain\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			telegramLogger{log.New(&buf, "", 0)}.Printf(tt.format, tt.args...)
			assert.Equal(t, tt.want, buf.String())
		})
	}
}

// mainArgsEnv carries the newline-separated command line from runMain to Test_mainProcess.
const mainArgsEnv = "TG_SPAM_TEST_MAIN_ARGS"

// Test_mainProcess is the child side of runMain and does nothing in a regular test run.
func Test_mainProcess(_ *testing.T) {
	args, ok := os.LookupEnv(mainArgsEnv)
	if !ok {
		return
	}
	os.Args = append([]string{"tg-spam"}, strings.Split(args, "\n")...)
	main()
}

// runMain calls main() in a child process, as main can exit, installs a signal handler and replaces the
// global loggers. The child gets no host environment, so it can't enable telegram or redirect the storage.
func runMain(t *testing.T, args ...string) (output string, exitCode int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	cmdArgs := []string{"-test.run=^Test_mainProcess$"}
	env := []string{mainArgsEnv + "=" + strings.Join(args, "\n")}
	if covDir := flag.Lookup("test.gocoverdir").Value.String(); covDir != "" {
		// the flag covers a normal return from main, the variable covers os.Exit
		cmdArgs = append(cmdArgs, "-test.gocoverdir="+covDir)
		env = append(env, "GOCOVERDIR="+covDir)
	}
	exe, err := os.Executable()
	require.NoError(t, err)
	cmd := exec.CommandContext(ctx, exe, cmdArgs...) //nolint:gosec // runs this test binary
	cmd.Dir = t.TempDir()
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	require.NoError(t, ctx.Err(), "main did not finish: %s", out)
	if err != nil {
		var exitErr *exec.ExitError
		require.ErrorAs(t, err, &exitErr, "%s", out)
	}
	return string(out), cmd.ProcessState.ExitCode()
}

func Test_main(t *testing.T) {
	writeSamples := func(t *testing.T, spam string) (dir string) {
		t.Helper()
		dir = t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, samplesSpamFile), []byte(spam+"\n"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, samplesHamFile), []byte("ham sample\n"), 0o600))
		return dir
	}
	presetSpam := func(t *testing.T, dbFile string) []string {
		t.Helper()
		db, err := engine.NewSqlite(dbFile, "gr1")
		require.NoError(t, err)
		defer db.Close()
		store, err := storage.NewSamples(t.Context(), db)
		require.NoError(t, err)
		res, err := store.Read(t.Context(), storage.SampleTypeSpam, storage.SampleOriginPreset)
		require.NoError(t, err)
		return res
	}

	t.Run("settings from the command line", func(t *testing.T) {
		dbFile := filepath.Join(t.TempDir(), "main.db")
		samples := writeSamples(t, "cli sample")

		out, code := runMain(t, "--instance-id=gr1", "--db="+dbFile, "--files.samples="+samples,
			"--files.dynamic="+t.TempDir(), "--convert=only")
		require.Equal(t, 0, code, out)
		assert.Equal(t, []string{"cli sample"}, presetSpam(t, dbFile))
		assert.FileExists(t, filepath.Join(samples, samplesSpamFile+".loaded"))
	})

	t.Run("settings saved by save-config are used with confdb, command line path wins", func(t *testing.T) {
		dbFile := filepath.Join(t.TempDir(), "main.db")
		stored, override := writeSamples(t, "stored sample"), writeSamples(t, "override sample")

		out, code := runMain(t, "--instance-id=gr1", "--db="+dbFile, "--files.samples="+stored,
			"--files.dynamic="+t.TempDir(), "--convert=only", "save-config")
		require.Equal(t, 0, code, out)
		assert.Empty(t, presetSpam(t, dbFile), "save-config must not start the application")

		out, code = runMain(t, "--instance-id=gr1", "--db="+dbFile, "--confdb", "--files.samples="+override)
		require.Equal(t, 0, code, "without the stored convert=only this run fails on missing telegram settings: %s", out)
		assert.Equal(t, []string{"override sample"}, presetSpam(t, dbFile))
		assert.FileExists(t, filepath.Join(stored, samplesSpamFile), "stored samples dir must stay untouched")
	})

	failures := []struct {
		name string
		args []string
		code int
		out  string
	}{
		{name: "help", args: []string{"--help"}, code: 2, out: "Application Options"},
		{name: "unknown flag", args: []string{"--no-such-flag"}, code: 1, out: "cli error"},
		{name: "invalid settings", args: []string{"--max-short-msg-count=-1"}, code: 1,
			out: "max-short-msg-count (-1) must be >= 0"},
		{name: "confdb without stored settings", args: []string{"--confdb", "--db=./empty.db"}, code: 1,
			out: "failed to load configuration from database"},
		{name: "telegram settings missing", args: []string{"--db=./main.db"}, code: 1,
			out: "telegram token and group are required"},
	}
	for _, tt := range failures {
		t.Run(tt.name, func(t *testing.T) {
			out, code := runMain(t, tt.args...)
			assert.Equal(t, tt.code, code, out)
			assert.Contains(t, out, tt.out)
		})
	}
}

func TestMakeSpamLogger(t *testing.T) {
	file, err := os.CreateTemp(os.TempDir(), "log")
	require.NoError(t, err)
	defer os.Remove(file.Name())

	db, err := engine.NewSqlite(":memory:", "gr1")
	require.NoError(t, err)
	defer db.Close()

	logger, err := makeSpamLogger(context.Background(), "gr1", file, db)
	require.NoError(t, err)

	msg := &bot.Message{
		From: bot.User{
			ID:          123,
			DisplayName: "Test User",
			Username:    "testuser",
		},
		Text: "Test message\nblah blah  \n\n\n",
	}

	response := &bot.Response{
		Text: "spam detected",
		CheckResults: []spamcheck.Response{
			{Name: "Check1", Spam: true, Details: "Details 1"},
			{Name: "Check2", Spam: false, Details: "Details 2"},
		},
	}

	logger.Save(msg, response)
	file.Close()

	// check that the message is saved to the log file
	file, err = os.Open(file.Name())
	require.NoError(t, err)
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := scanner.Text()
		t.Log(line)

		var logEntry map[string]any
		err = json.Unmarshal([]byte(line), &logEntry)
		require.NoError(t, err)

		assert.Equal(t, "Test User", logEntry["display_name"])
		assert.Equal(t, "testuser", logEntry["user_name"])
		assert.InEpsilon(t, float64(123), logEntry["user_id"], 0.0001) // json.Unmarshal converts numbers to float64
		assert.Equal(t, "Test message blah blah", logEntry["text"])
	}
	require.NoError(t, scanner.Err())

	// check that the message is saved to the database
	savedMsgs := []storage.DetectedSpamInfo{}
	err = db.Select(&savedMsgs, "SELECT text, user_id, user_name, timestamp, checks FROM detected_spam")
	require.NoError(t, err)
	require.Len(t, savedMsgs, 1)
	assert.Equal(t, "Test message blah blah", savedMsgs[0].Text)
	assert.Equal(t, "testuser", savedMsgs[0].UserName)
	assert.Equal(t, int64(123), savedMsgs[0].UserID)
	assert.JSONEq(t, `[{"name":"Check1","spam":true,"details":"Details 1"},{"name":"Check2","spam":false,"details":"Details 2"}]`,
		savedMsgs[0].ChecksJSON)

}

func TestRunSaveConfig(t *testing.T) {
	setupLog(true)
	ctx := context.Background()

	t.Run("invalid prohibited-langs is refused before persistence", func(t *testing.T) {
		dbFile := filepath.Join(t.TempDir(), "invalid.db")
		settings := &config.Settings{
			InstanceID:         "test-instance",
			ProhibitedLangs:    "klingon",
			ProhibitedLangsMin: 3,
			Transient:          config.TransientSettings{DataBaseURL: dbFile},
		}

		code := runSaveConfig(settings)
		assert.Equal(t, 1, code, "invalid config must fail save with non-zero exit code")

		// nothing should have been persisted: loading finds no config
		loaded := &config.Settings{
			InstanceID: "test-instance",
			Transient:  config.TransientSettings{DataBaseURL: dbFile, ConfigDB: true},
		}
		err := loadConfigFromDB(ctx, loaded, nil)
		require.Error(t, err, "invalid config must not have been persisted")
	})

	t.Run("min below one with non-empty list is refused", func(t *testing.T) {
		dbFile := filepath.Join(t.TempDir(), "badmin.db")
		settings := &config.Settings{
			InstanceID:         "test-instance",
			ProhibitedLangs:    "chinese",
			ProhibitedLangsMin: 0,
			Transient:          config.TransientSettings{DataBaseURL: dbFile},
		}

		code := runSaveConfig(settings)
		assert.Equal(t, 1, code, "non-empty list with min<1 must fail save")

		loaded := &config.Settings{
			InstanceID: "test-instance",
			Transient:  config.TransientSettings{DataBaseURL: dbFile, ConfigDB: true},
		}
		err := loadConfigFromDB(ctx, loaded, nil)
		require.Error(t, err, "invalid config must not have been persisted")
	})

	t.Run("valid config is persisted", func(t *testing.T) {
		dbFile := filepath.Join(t.TempDir(), "valid.db")
		settings := &config.Settings{
			InstanceID:         "test-instance",
			ProhibitedLangs:    "chinese",
			ProhibitedLangsMin: 3,
			Transient:          config.TransientSettings{DataBaseURL: dbFile},
		}

		code := runSaveConfig(settings)
		require.Equal(t, 0, code, "valid config must save successfully")

		loaded := &config.Settings{
			InstanceID: "test-instance",
			Transient:  config.TransientSettings{DataBaseURL: dbFile, ConfigDB: true},
		}
		err := loadConfigFromDB(ctx, loaded, nil)
		require.NoError(t, err, "valid config must be loadable after save")
		assert.Equal(t, "chinese", loaded.ProhibitedLangs)
		assert.Equal(t, 3, loaded.ProhibitedLangsMin)
	})
}

// Helper function to create settings for testing
func makeTestSettings() *config.Settings {
	return &config.Settings{
		InstanceID: "test-instance",
		Logger: config.LoggerSettings{
			Enabled:    false,
			FileName:   "/tmp/test.log",
			MaxSize:    "10M",
			MaxBackups: 1,
		},
		Files: config.FilesSettings{
			SamplesDataPath: "/tmp/samples",
			DynamicDataPath: "/tmp/dynamic",
		},
		Transient: config.TransientSettings{
			Dbg: true,
		},
	}
}

func TestMakeSpamLogWriter(t *testing.T) {
	setupLog(true, "super-secret-token")
	t.Run("happy path", func(t *testing.T) {
		file, err := os.CreateTemp(os.TempDir(), "log")
		require.NoError(t, err)
		defer os.Remove(file.Name())

		settings := makeTestSettings()
		settings.Logger.Enabled = true
		settings.Logger.FileName = file.Name()
		settings.Logger.MaxSize = "1M"
		settings.Logger.MaxBackups = 1

		writer, err := makeSpamLogWriter(settings)
		require.NoError(t, err)

		_, err = writer.Write([]byte("Test log entry\n"))
		require.NoError(t, err)
		err = writer.Close()
		require.NoError(t, err)

		file, err = os.Open(file.Name())
		require.NoError(t, err)

		content, err := io.ReadAll(file)
		require.NoError(t, err)
		assert.Equal(t, "Test log entry\n", string(content))
	})

	t.Run("failed on wrong size", func(t *testing.T) {
		settings := makeTestSettings()
		settings.Logger.Enabled = true
		settings.Logger.FileName = "/tmp"
		settings.Logger.MaxSize = "1f"
		settings.Logger.MaxBackups = 1

		writer, err := makeSpamLogWriter(settings)
		require.Error(t, err)
		t.Log(err)
		assert.Nil(t, writer)
	})

	t.Run("disabled", func(t *testing.T) {
		settings := makeTestSettings()
		settings.Logger.Enabled = false
		settings.Logger.FileName = "/tmp"
		settings.Logger.MaxSize = "10M"
		settings.Logger.MaxBackups = 1

		writer, err := makeSpamLogWriter(settings)
		require.NoError(t, err)
		assert.IsType(t, nopWriteCloser{}, writer)
	})
}

func Test_makeDetector(t *testing.T) {
	t.Run("basic settings", func(t *testing.T) {
		settings := makeTestSettings()
		res := makeDetector(settings)
		assert.NotNil(t, res)
	})

	t.Run("with first msgs count", func(t *testing.T) {
		settings := makeTestSettings()
		settings.OpenAI.Token = "123"
		settings.Files.SamplesDataPath = "/tmp"
		settings.Files.DynamicDataPath = "/tmp"
		settings.FirstMessagesCount = 10

		res := makeDetector(settings)
		assert.NotNil(t, res)
		assert.Equal(t, 10, res.FirstMessagesCount)
		assert.True(t, res.FirstMessageOnly)
	})

	t.Run("with first msgs count and paranoid", func(t *testing.T) {
		settings := makeTestSettings()
		settings.OpenAI.Token = "123"
		settings.Files.SamplesDataPath = "/tmp"
		settings.Files.DynamicDataPath = "/tmp"
		settings.FirstMessagesCount = 10
		settings.ParanoidMode = true

		res := makeDetector(settings)
		assert.NotNil(t, res)
		assert.Equal(t, 0, res.FirstMessagesCount)
		assert.False(t, res.FirstMessageOnly)
	})

	t.Run("cas token is passed to the detector", func(t *testing.T) {
		settings := makeTestSettings()
		settings.CAS.API = "https://cas.example.com"
		settings.CAS.Token = "cas-token"

		res := makeDetector(settings)
		assert.Equal(t, "https://cas.example.com", res.CasAPI)
		assert.Equal(t, "cas-token", res.CasToken)
	})

	t.Run("cas warning depends on url and token", func(t *testing.T) {
		tests := []struct {
			name, api, token string
			warn             bool
		}{
			{name: "url without token", api: "https://api.cas.chat", warn: true},
			{name: "url with token", api: "https://api.cas.chat", token: "cas-token"},
			{name: "no url", token: "cas-token"},
			{name: "nothing set"},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				buf := &bytes.Buffer{}
				prev := log.Writer()
				log.SetOutput(buf)
				defer log.SetOutput(prev)

				settings := makeTestSettings()
				settings.CAS.API, settings.CAS.Token = tt.api, tt.token
				makeDetector(settings)
				assert.Equal(t, tt.warn, strings.Contains(buf.String(), "CAS check disabled"), buf.String())
			})
		}
	})

	t.Run("with max short msg count", func(t *testing.T) {
		settings := makeTestSettings()
		settings.MaxShortMsgCount = 3
		settings.FirstMessagesCount = 2

		res := makeDetector(settings)
		assert.NotNil(t, res)
		assert.Equal(t, 3, res.MaxShortMsgCount)
		assert.Equal(t, 2, res.FirstMessagesCount)
	})

	t.Run("max short msg count default zero", func(t *testing.T) {
		settings := makeTestSettings()

		res := makeDetector(settings)
		assert.NotNil(t, res)
		assert.Equal(t, 0, res.MaxShortMsgCount)
	})

	t.Run("with prohibited langs", func(t *testing.T) {
		settings := makeTestSettings()
		settings.ProhibitedLangs = "chinese,russian"
		settings.ProhibitedLangsMin = 4

		res := makeDetector(settings)
		assert.NotNil(t, res)
		require.Len(t, res.ProhibitedScripts, 2)
		assert.Contains(t, res.ProhibitedScripts, "Han")
		assert.Contains(t, res.ProhibitedScripts, "Cyrillic")
		assert.Equal(t, 4, res.ProhibitedLangsMin)
	})

	t.Run("prohibited langs empty by default", func(t *testing.T) {
		settings := makeTestSettings()

		res := makeDetector(settings)
		assert.NotNil(t, res)
		assert.Empty(t, res.ProhibitedScripts)
	})

	// the image-only threshold is captured inside an opaque metaCheck closure, so exercise the
	// override-vs-fallback selection through Check and assert on the named "images" response
	imagesResp := func(cr []spamcheck.Response) (spamcheck.Response, bool) {
		for _, r := range cr {
			if r.Name == "images" {
				return r, true
			}
		}
		return spamcheck.Response{}, false
	}

	t.Run("image-only uses image-text-len override", func(t *testing.T) {
		settings := makeTestSettings()
		settings.Meta.ImageOnly = true
		settings.Meta.ImageTextLen = 40
		settings.MinMsgLen = 50

		det := makeDetector(settings)
		// 45-rune caption sits above the 40 override but below the 50 fallback; with the
		// override active the images check must not flag it
		_, cr := det.Check(spamcheck.Request{Msg: strings.Repeat("a", 45), Meta: spamcheck.MetaData{Images: 1}})
		img, ok := imagesResp(cr)
		require.True(t, ok, "images check must run")
		assert.False(t, img.Spam, "45-rune caption is above the 40 override, not spam")
	})

	t.Run("image-only falls back to min-msg-len when image-text-len is zero", func(t *testing.T) {
		settings := makeTestSettings()
		settings.Meta.ImageOnly = true
		settings.Meta.ImageTextLen = 0 // fall back to MinMsgLen
		settings.MinMsgLen = 50

		det := makeDetector(settings)
		// same 45-rune caption is below the 50 min-msg-len fallback, so it must be flagged
		_, cr := det.Check(spamcheck.Request{Msg: strings.Repeat("a", 45), Meta: spamcheck.MetaData{Images: 1}})
		img, ok := imagesResp(cr)
		require.True(t, ok, "images check must run")
		assert.True(t, img.Spam, "45-rune caption is below the 50 min-msg-len fallback, spam")
	})

	documentsResp := func(cr []spamcheck.Response) (spamcheck.Response, bool) {
		for _, r := range cr {
			if r.Name == "documents" {
				return r, true
			}
		}
		return spamcheck.Response{}, false
	}

	t.Run("document-only registers the check when enabled", func(t *testing.T) {
		settings := makeTestSettings()
		settings.Meta.DocumentsOnly = true
		settings.MinMsgLen = 50

		det := makeDetector(settings)
		// 45-rune caption is below the 50 min-msg-len threshold, so it must be flagged; this
		// pins that makeDetector wires DocumentsCheck to settings.MinMsgLen, not some other value
		_, cr := det.Check(spamcheck.Request{
			Msg: strings.Repeat("a", 45), UserID: "u1", Meta: spamcheck.MetaData{HasDocument: true},
		})
		doc, ok := documentsResp(cr)
		require.True(t, ok, "documents check must run")
		assert.True(t, doc.Spam, "45-rune caption is below the 50 min-msg-len threshold, spam")
	})

	t.Run("document-only does not register the check when disabled", func(t *testing.T) {
		settings := makeTestSettings()
		settings.Meta.DocumentsOnly = false

		det := makeDetector(settings)
		_, cr := det.Check(spamcheck.Request{Msg: "", UserID: "u1", Meta: spamcheck.MetaData{HasDocument: true}})
		_, ok := documentsResp(cr)
		assert.False(t, ok, "documents check must not run when disabled")
	})

	stickerResp := func(cr []spamcheck.Response) (spamcheck.Response, bool) {
		for _, r := range cr {
			if r.Name == "sticker" {
				return r, true
			}
		}
		return spamcheck.Response{}, false
	}

	t.Run("sticker registers the check when enabled", func(t *testing.T) {
		settings := makeTestSettings()
		settings.Meta.Sticker = true

		det := makeDetector(settings)
		spam, cr := det.Check(spamcheck.Request{Msg: "", UserID: "u1", Meta: spamcheck.MetaData{HasSticker: true}})
		st, ok := stickerResp(cr)
		require.True(t, ok, "sticker check must run")
		assert.True(t, st.Spam)
		assert.True(t, spam)
	})

	t.Run("sticker does not register the check when disabled", func(t *testing.T) {
		settings := makeTestSettings()

		det := makeDetector(settings)
		_, cr := det.Check(spamcheck.Request{Msg: "", UserID: "u1", Meta: spamcheck.MetaData{HasSticker: true}})
		_, ok := stickerResp(cr)
		assert.False(t, ok, "sticker check must not run when disabled")
	})
}

func Test_makeDetectorMetaChecks(t *testing.T) {
	const minMsgLen = 50
	shortText := strings.Repeat("a", minMsgLen-5)
	tests := []struct {
		name    string
		check   string
		enable  func(*config.Settings)
		req     spamcheck.Request
		details string
	}{
		{"links limit", "links", func(s *config.Settings) { s.Meta.LinksLimit = 1 },
			spamcheck.Request{Msg: "text", Meta: spamcheck.MetaData{Links: 2}}, "too many links 2/1"},
		{"mentions limit", "mentions", func(s *config.Settings) { s.Meta.MentionsLimit = 1 },
			spamcheck.Request{Msg: "text", Meta: spamcheck.MetaData{Mentions: 2}}, "too many mentions 2/1"},
		{"video only", "videos", func(s *config.Settings) { s.Meta.VideosOnly = true },
			spamcheck.Request{Msg: shortText, Meta: spamcheck.MetaData{HasVideo: true}}, "video with short text (45 chars)"},
		{"audio only", "audio", func(s *config.Settings) { s.Meta.AudiosOnly = true },
			spamcheck.Request{Msg: shortText, Meta: spamcheck.MetaData{HasAudio: true}}, "audio with short text (45 chars)"},
		{"links only", "link-only", func(s *config.Settings) { s.Meta.LinksOnly = true },
			spamcheck.Request{Msg: "https://example.com"}, "message contains links only"},
		{"mention only", "mention-only", func(s *config.Settings) { s.Meta.MentionOnly = true },
			spamcheck.Request{Msg: "@user 3", Meta: spamcheck.MetaData{Mentions: 1}}, "message contains mentions only"},
		{"forward", "forward", func(s *config.Settings) { s.Meta.Forward = true },
			spamcheck.Request{Msg: "text", Meta: spamcheck.MetaData{HasForward: true}}, "forwarded message"},
		{"keyboard", "keyboard", func(s *config.Settings) { s.Meta.Keyboard = true },
			spamcheck.Request{Msg: "text", Meta: spamcheck.MetaData{HasKeyboard: true}}, "message with keyboard"},
		{"contact only", "contact", func(s *config.Settings) { s.Meta.ContactOnly = true },
			spamcheck.Request{Meta: spamcheck.MetaData{HasContact: true}}, "contact without text"},
		{"username symbols", "username-symbols", func(s *config.Settings) { s.Meta.UsernameSymbols = "$" },
			spamcheck.Request{Msg: "text", UserName: "ca$h"}, "username contains prohibited symbol '$'"},
		{"giveaway", "giveaway", func(s *config.Settings) { s.Meta.Giveaway = true },
			spamcheck.Request{Msg: "text", Meta: spamcheck.MetaData{HasGiveaway: true}}, "giveaway message"},
		{"external reply", "external-reply", func(s *config.Settings) { s.Meta.ExternalReply = true },
			spamcheck.Request{Msg: "text", Meta: spamcheck.MetaData{HasExternalReply: true}}, "external reply"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			settings := makeTestSettings()
			settings.MinMsgLen = minMsgLen
			settings.Meta.LinksLimit, settings.Meta.MentionsLimit = -1, -1
			hasName := func(r spamcheck.Response) bool { return r.Name == tt.check }

			_, cr := makeDetector(settings).Check(tt.req)
			assert.False(t, slices.ContainsFunc(cr, hasName), "%s must not run when disabled", tt.check)

			tt.enable(settings)
			spam, cr := makeDetector(settings).Check(tt.req)
			idx := slices.IndexFunc(cr, hasName)
			require.GreaterOrEqual(t, idx, 0, "%s must run when enabled", tt.check)
			assert.True(t, cr[idx].Spam)
			assert.Equal(t, tt.details, cr[idx].Details)
			assert.True(t, spam)
		})
	}
}

func Test_makeDetectorAbnormalSpacing(t *testing.T) {
	settings := makeTestSettings()
	settings.AbnormalSpace = config.AbnormalSpaceSettings{
		Enabled: true, SpaceRatioThreshold: 0.3, ShortWordRatioThreshold: 0.7, ShortWordLen: 3, MinWords: 5,
	}

	res := makeDetector(settings)
	assert.True(t, res.AbnormalSpacing.Enabled)
	assert.InDelta(t, 0.3, res.AbnormalSpacing.SpaceRatioThreshold, 0.0001)
	assert.InDelta(t, 0.7, res.AbnormalSpacing.ShortWordRatioThreshold, 0.0001)
	assert.Equal(t, 3, res.AbnormalSpacing.ShortWordLen)
	assert.Equal(t, 5, res.AbnormalSpacing.MinWordsCount)
}

func Test_makeDetectorOpenAIRequest(t *testing.T) {
	var body []byte
	var auth string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		body, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant",` +
			`"content":"{\"spam\":true,\"reason\":\"ad\",\"confidence\":90}"}}]}`))
	}))
	defer ts.Close()

	settings := makeTestSettings()
	settings.OpenAI.Token = "openai-token"
	settings.OpenAI.APIBase = ts.URL
	settings.OpenAI.Model = "test-model"
	settings.OpenAI.Prompt = "custom prompt"

	spam, cr := makeDetector(settings).Check(spamcheck.Request{Msg: "message to judge", UserID: "123"})
	assert.True(t, spam, "%+v", cr)
	assert.Equal(t, "Bearer openai-token", auth)
	assert.Contains(t, string(body), `"model":"test-model"`)
	assert.Contains(t, string(body), "custom prompt")
}

func Test_makeDetectorGeminiRequest(t *testing.T) {
	var body []byte
	var urlPath, apiKey string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		urlPath, apiKey = r.URL.Path, r.Header.Get("x-goog-api-key")
		body, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"candidates":[{"finishReason":"STOP","content":{"role":"model",` +
			`"parts":[{"text":"{\"spam\":true,\"reason\":\"ad\",\"confidence\":90}"}]}}]}`))
	}))
	defer ts.Close()
	t.Setenv("GOOGLE_GEMINI_BASE_URL", ts.URL)

	settings := makeTestSettings()
	settings.Gemini.Token = "gemini-token"
	settings.Gemini.Model = "test-model"
	settings.Gemini.Prompt = "custom prompt"

	spam, cr := makeDetector(settings).Check(spamcheck.Request{Msg: "message to judge", UserID: "123"})
	assert.True(t, spam, "%+v", cr)
	assert.Equal(t, "gemini-token", apiKey)
	assert.Contains(t, urlPath, "test-model")
	assert.Contains(t, string(body), "custom prompt")
}

func Test_initLuaPlugins(t *testing.T) {
	t.Run("basic plugin initialization", func(t *testing.T) {
		settings := makeTestSettings()
		settings.LuaPlugins.Enabled = true
		settings.LuaPlugins.PluginsDir = "/path/to/plugins"
		settings.LuaPlugins.EnabledPlugins = []string{"plugin1", "plugin2"}
		settings.LuaPlugins.DynamicReload = true

		detector := makeDetector(makeTestSettings()) // create a clean detector

		// run the function to test
		initLuaPlugins(detector, settings)

		// verify that the detector's config matches the settings
		assert.True(t, detector.LuaPlugins.Enabled)
		assert.Equal(t, "/path/to/plugins", detector.LuaPlugins.PluginsDir)
		assert.Equal(t, []string{"plugin1", "plugin2"}, detector.LuaPlugins.EnabledPlugins)
		assert.True(t, detector.LuaPlugins.DynamicReload)

		// verify the Lua engine was initialized
		// we can't directly check detector.luaEngine since it's unexported
		// but we can infer it's initialized because the settings were applied
	})

	t.Run("all enabled plugins", func(t *testing.T) {
		settings := makeTestSettings()
		settings.LuaPlugins.Enabled = true
		settings.LuaPlugins.PluginsDir = "/path/to/plugins"
		// no specific plugins enabled - should enable all
		settings.LuaPlugins.DynamicReload = false

		detector := makeDetector(makeTestSettings()) // create a clean detector

		// run the function to test
		initLuaPlugins(detector, settings)

		// verify the settings were transferred
		assert.True(t, detector.LuaPlugins.Enabled)
		assert.Equal(t, "/path/to/plugins", detector.LuaPlugins.PluginsDir)
		assert.Empty(t, detector.LuaPlugins.EnabledPlugins)
		assert.False(t, detector.LuaPlugins.DynamicReload)
	})

	t.Run("unrestricted libraries only on request", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "env.lua"), []byte(`
local home = os.getenv("HOME")
function check(req)
	return false, ""
end
`), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "plain.lua"), []byte(`
function check(req)
	return false, ""
end
`), 0o600))

		settings := makeTestSettings()
		settings.LuaPlugins.Enabled = true
		settings.LuaPlugins.PluginsDir = dir
		detector := makeDetector(makeTestSettings())
		initLuaPlugins(detector, settings)
		assert.Equal(t, []string{"plain"}, detector.GetLuaPluginNames())

		settings.Transient.LuaUnrestricted = true
		detector = makeDetector(makeTestSettings())
		initLuaPlugins(detector, settings)
		assert.Equal(t, []string{"env", "plain"}, detector.GetLuaPluginNames())
	})
}

func Test_makeSpamBot(t *testing.T) {
	ctx := t.Context()

	t.Run("no settings", func(t *testing.T) {
		settings := makeTestSettings()
		_, err := makeSpamBot(ctx, settings, nil, nil)
		assert.Error(t, err)
	})

	t.Run("with valid settings", func(t *testing.T) {
		tmpDir := t.TempDir()

		settings := makeTestSettings()
		settings.Files.SamplesDataPath = tmpDir
		settings.Files.DynamicDataPath = tmpDir
		settings.InstanceID = "gr1"

		detector := makeDetector(settings)
		db, err := engine.NewSqlite(path.Join(tmpDir, "tg-spam.db"), "gr1")
		require.NoError(t, err)
		defer db.Close()

		samplesStore, err := storage.NewSamples(ctx, db)
		require.NoError(t, err)
		err = samplesStore.Add(ctx, storage.SampleTypeSpam, storage.SampleOriginPreset, "spam1")
		require.NoError(t, err)
		err = samplesStore.Add(ctx, storage.SampleTypeHam, storage.SampleOriginPreset, "ham1")
		require.NoError(t, err)

		res, err := makeSpamBot(ctx, settings, db, detector)
		require.NoError(t, err)
		assert.NotNil(t, res)
	})
}

func Test_activateServerOnly(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	settings := makeTestSettings()
	settings.Server.Enabled = true
	settings.Server.ListenAddr = ":9988"
	settings.Transient.WebAuthPasswd = "auto"
	settings.InstanceID = "gr1"
	settings.Transient.DataBaseURL = fmt.Sprintf("sqlite://%s", path.Join(t.TempDir(), "tg-spam.db"))

	// create sample directories
	settings.Files.SamplesDataPath = t.TempDir()
	settings.Files.DynamicDataPath = t.TempDir()

	// write some sample files
	fh, err := os.Create(path.Join(settings.Files.SamplesDataPath, "spam-samples.txt"))
	require.NoError(t, err)
	_, err = fh.WriteString("spam1\nspam2\nspam3\n")
	require.NoError(t, err)
	fh.Close()

	fh, err = os.Create(path.Join(settings.Files.SamplesDataPath, "ham-samples.txt"))
	require.NoError(t, err)
	_, err = fh.WriteString("ham1\nham2\nham3\n")
	require.NoError(t, err)
	fh.Close()

	done := make(chan struct{})
	go func() {
		execErr := execute(ctx, settings, nil)
		assert.NoError(t, execErr)
		close(done)
	}()

	// wait for server to be ready
	require.Eventually(t, func() bool {
		resp, getErr := http.Get("http://localhost:9988/ping")
		if getErr != nil {
			return false
		}
		defer resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}, time.Second*5, time.Millisecond*100, "server did not start")

	resp, err := http.Get("http://localhost:9988/ping")
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, "pong", string(body))
	cancel()
	<-done
}

func Test_activateServerAuthHashOnly(t *testing.T) {
	// regression for issue #381: SERVER_AUTH left at default "auto" with
	// SERVER_AUTH_HASH explicitly set must authenticate via hash alone, both
	// on the webUI and on authApi routes.
	const knownPassword = "secret-known-pass"
	authHash, err := rest.GenerateBcryptHash(knownPassword)
	require.NoError(t, err)

	baseURL := runActivateServerForTest(t, ":9989", "auto", authHash)

	t.Run("webUI correct password accepted", func(t *testing.T) {
		req, err := http.NewRequest(http.MethodGet, baseURL+"/", http.NoBody)
		require.NoError(t, err)
		req.SetBasicAuth("tg-spam", knownPassword)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		assert.Equal(t, http.StatusOK, resp.StatusCode)
	})

	t.Run("webUI wrong password rejected", func(t *testing.T) {
		req, err := http.NewRequest(http.MethodGet, baseURL+"/", http.NoBody)
		require.NoError(t, err)
		req.SetBasicAuth("tg-spam", "wrong-password")
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	})

	t.Run("authApi correct password accepted", func(t *testing.T) {
		req, err := http.NewRequest(http.MethodGet, baseURL+"/settings", http.NoBody)
		require.NoError(t, err)
		req.SetBasicAuth("tg-spam", knownPassword)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		assert.Equal(t, http.StatusOK, resp.StatusCode)
	})

	t.Run("authApi wrong password rejected", func(t *testing.T) {
		req, err := http.NewRequest(http.MethodGet, baseURL+"/settings", http.NoBody)
		require.NoError(t, err)
		req.SetBasicAuth("tg-spam", "wrong-password")
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	})
}

func Test_activateServerAuthHashOverridesExplicitPasswd(t *testing.T) {
	// when both SERVER_AUTH (explicit) and SERVER_AUTH_HASH are set, hash wins:
	// the explicit password must not be accepted, only the hash-matching one.
	const knownPassword = "hash-matching-pass"
	const explicitPassword = "ignored-explicit-pass"
	authHash, err := rest.GenerateBcryptHash(knownPassword)
	require.NoError(t, err)

	baseURL := runActivateServerForTest(t, ":9990", explicitPassword, authHash)

	t.Run("hash-matching password accepted", func(t *testing.T) {
		req, err := http.NewRequest(http.MethodGet, baseURL+"/", http.NoBody)
		require.NoError(t, err)
		req.SetBasicAuth("tg-spam", knownPassword)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		assert.Equal(t, http.StatusOK, resp.StatusCode)
	})

	t.Run("explicit password ignored", func(t *testing.T) {
		req, err := http.NewRequest(http.MethodGet, baseURL+"/", http.NoBody)
		require.NoError(t, err)
		req.SetBasicAuth("tg-spam", explicitPassword)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	})
}

// runActivateServerForTest boots the full execute() flow with a minimal set of
// settings sufficient for web-server-only mode, waits for /ping to respond, and
// returns the base URL. Cleanup (context cancel + goroutine join) is registered
// via t.Cleanup.
func runActivateServerForTest(t *testing.T, listenAddr, authPasswd, authHash string) string {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())

	settings := makeTestSettings()
	settings.Server.Enabled = true
	settings.Server.ListenAddr = listenAddr
	settings.Server.AuthHash = authHash
	settings.Transient.WebAuthPasswd = authPasswd
	settings.InstanceID = "gr1"
	settings.Transient.DataBaseURL = fmt.Sprintf("sqlite://%s", path.Join(t.TempDir(), "tg-spam.db"))
	settings.Files.SamplesDataPath = t.TempDir()
	settings.Files.DynamicDataPath = t.TempDir()

	fh, err := os.Create(path.Join(settings.Files.SamplesDataPath, "spam-samples.txt"))
	require.NoError(t, err)
	_, err = fh.WriteString("spam1\nspam2\nspam3\n")
	require.NoError(t, err)
	require.NoError(t, fh.Close())

	fh, err = os.Create(path.Join(settings.Files.SamplesDataPath, "ham-samples.txt"))
	require.NoError(t, err)
	_, err = fh.WriteString("ham1\nham2\nham3\n")
	require.NoError(t, err)
	require.NoError(t, fh.Close())

	done := make(chan struct{})
	go func() {
		execErr := execute(ctx, settings, nil)
		assert.NoError(t, execErr)
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	baseURL := "http://localhost" + listenAddr
	require.Eventually(t, func() bool {
		pingResp, pingErr := http.Get(baseURL + "/ping")
		if pingErr != nil {
			return false
		}
		defer pingResp.Body.Close()
		return pingResp.StatusCode == http.StatusOK
	}, time.Second*5, time.Millisecond*100, "server did not start")

	return baseURL
}

func Test_checkVolumeMount(t *testing.T) {
	prepEnvAndFileSystem := func(settings *config.Settings, envValue string, dynamicDataPath string, notMountedExists bool) func() {
		os.Setenv("TGSPAM_IN_DOCKER", envValue)

		tempDir, _ := os.MkdirTemp("", "test")
		if dynamicDataPath != "" {
			os.MkdirAll(filepath.Join(tempDir, dynamicDataPath), os.ModePerm)
		}

		if notMountedExists {
			os.WriteFile(filepath.Join(tempDir, dynamicDataPath, ".not_mounted"), []byte{}, 0o644)
		}

		if dynamicDataPath == "" {
			dynamicDataPath = "dynamic"
		}
		settings.Files.DynamicDataPath = filepath.Join(tempDir, dynamicDataPath)

		return func() {
			os.RemoveAll(tempDir)
		}
	}

	tests := []struct {
		name             string
		envValue         string
		dynamicDataPath  string
		notMountedExists bool
		expectedOk       bool
	}{
		{
			name:            "not in docker",
			envValue:        "0",
			dynamicDataPath: "",
			expectedOk:      true,
		},
		{
			name:             "in Docker, path mounted, no .not_mounted",
			envValue:         "1",
			dynamicDataPath:  "dynamic",
			notMountedExists: false,
			expectedOk:       true,
		},
		{
			name:             "in docker, .not_mounted exists",
			envValue:         "1",
			dynamicDataPath:  "dynamic",
			notMountedExists: true,
			expectedOk:       false,
		},
		{
			name:             "not in docker, .not_mounted exists",
			envValue:         "0",
			dynamicDataPath:  "dynamic",
			notMountedExists: true,
			expectedOk:       true,
		},
		{
			name:             "in docker, path not mounted",
			envValue:         "1",
			dynamicDataPath:  "",
			notMountedExists: false,
			expectedOk:       false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			settings := makeTestSettings()
			cleanup := prepEnvAndFileSystem(settings, tt.envValue, tt.dynamicDataPath, tt.notMountedExists)
			defer cleanup()

			ok := checkVolumeMount(settings)
			assert.Equal(t, tt.expectedOk, ok)
		})
	}
}

func Test_expandPath(t *testing.T) {
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	currentDir, err := os.Getwd()
	require.NoError(t, err)

	tests := []struct {
		name string
		path string
		want string
	}{
		{"Empty Path", "", ""},
		{"Home Directory", "~", home},
		{"Relative Path", ".", ""},
		{"Relative Path with directory", "data", filepath.Join(currentDir, "data")},
		{"Absolute Path", "/tmp", "/tmp"},
		{"Path with Tilde and Subdirectory", "~/Documents", filepath.Join(home, "Documents")},
		{"Path with Multiple Relative Directories", "../parent/child", ""},
		{"Path with Special Characters", "data/special @#$/file", ""},
		{"Invalid Path", "/some/nonexistent/path", "/some/nonexistent/path"},
		{"Home Directory with Trailing Slash", "~/", home},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := expandPath(tt.path)

			switch {
			case strings.Contains(tt.path, "~"):
				assert.Equal(t, filepath.Join(home, tt.path[1:]), got)
			case tt.path == ".", strings.HasPrefix(tt.path, ".."), strings.Contains(tt.path, "/"):
				// for relative paths, paths starting with "..", and paths with special characters
				expected, err := filepath.Abs(tt.path)
				require.NoError(t, err)
				assert.Equal(t, expected, got)
			default:
				// for absolute paths and invalid paths
				assert.Equal(t, tt.want, got)
			}
		})
	}
}

func Test_normalizeFilePaths(t *testing.T) {
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	wd, err := os.Getwd()
	require.NoError(t, err)

	t.Run("expands tilde and applies samples fallback when empty", func(t *testing.T) {
		s := &config.Settings{Files: config.FilesSettings{DynamicDataPath: "~/tg-data", SamplesDataPath: ""}}
		normalizeFilePaths(s)
		assert.Equal(t, filepath.Join(home, "tg-data"), s.Files.DynamicDataPath)
		assert.Equal(t, filepath.Join(home, "tg-data"), s.Files.SamplesDataPath,
			"empty samples path must inherit the normalized dynamic path")
	})

	t.Run("expands relative dynamic path to absolute", func(t *testing.T) {
		s := &config.Settings{Files: config.FilesSettings{DynamicDataPath: "data", SamplesDataPath: ""}}
		normalizeFilePaths(s)
		assert.Equal(t, filepath.Join(wd, "data"), s.Files.DynamicDataPath)
		assert.Equal(t, filepath.Join(wd, "data"), s.Files.SamplesDataPath)
	})

	t.Run("expands non-empty samples path independently", func(t *testing.T) {
		s := &config.Settings{Files: config.FilesSettings{DynamicDataPath: "/var/dynamic", SamplesDataPath: "~/samples"}}
		normalizeFilePaths(s)
		assert.Equal(t, "/var/dynamic", s.Files.DynamicDataPath)
		assert.Equal(t, filepath.Join(home, "samples"), s.Files.SamplesDataPath,
			"non-empty samples path must be expanded, not replaced by dynamic path")
	})
}

func Test_migrateSamples(t *testing.T) {
	tmpDir := t.TempDir()
	settings := makeTestSettings()
	settings.Files.SamplesDataPath, settings.Files.DynamicDataPath = tmpDir, tmpDir
	settings.InstanceID = "gr1"

	t.Run("full migration", func(t *testing.T) {
		db, err := engine.NewSqlite(":memory:", "gr1")
		require.NoError(t, err)
		defer db.Close()
		store, err := storage.NewSamples(context.Background(), db)
		require.NoError(t, err)

		// create new files for migration, all 4 files should be migrated
		require.NoError(t, os.WriteFile(filepath.Join(settings.Files.SamplesDataPath, samplesSpamFile),
			[]byte("new spam1\nnew spam2\nnew spam 3"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(settings.Files.DynamicDataPath, samplesHamFile),
			[]byte("new ham1\nnew ham2"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(settings.Files.SamplesDataPath, dynamicSpamFile),
			[]byte("new dspam1\nnew dspam2\nnew dspam3"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(settings.Files.DynamicDataPath, dynamicHamFile),
			[]byte("new dham1\nnew dham2"), 0o600))

		err = migrateSamples(context.Background(), settings, store)
		require.NoError(t, err)

		// verify all files migrated
		_, err = os.Stat(filepath.Join(settings.Files.SamplesDataPath, samplesSpamFile))
		require.Error(t, err, "original file should be renamed")
		_, err = os.Stat(filepath.Join(settings.Files.DynamicDataPath, samplesHamFile))
		require.Error(t, err, "original file should be renamed")
		_, err = os.Stat(filepath.Join(settings.Files.SamplesDataPath, dynamicSpamFile))
		require.Error(t, err, "original file should be renamed")
		_, err = os.Stat(filepath.Join(settings.Files.DynamicDataPath, dynamicHamFile))
		require.Error(t, err, "original file should be renamed")

		s, err := store.Stats(context.Background())
		require.NoError(t, err)
		assert.Equal(t, 6, s.TotalSpam)
		assert.Equal(t, 4, s.TotalHam)

		res, err := store.Read(context.Background(), storage.SampleTypeSpam, storage.SampleOriginUser)
		require.NoError(t, err)
		assert.Len(t, res, 3)
		assert.Equal(t, "new dspam1", res[0])
		assert.Equal(t, "new dspam2", res[1])
		assert.Equal(t, "new dspam3", res[2])
	})

	t.Run("nil storage", func(t *testing.T) {
		err := migrateSamples(context.Background(), settings, nil)
		assert.Error(t, err)
	})

	t.Run("already migrated", func(t *testing.T) {
		db, err := engine.NewSqlite(":memory:", "gr1")
		require.NoError(t, err)
		defer db.Close()
		store, err := storage.NewSamples(context.Background(), db)
		require.NoError(t, err)

		// create already loaded files
		require.NoError(t, os.WriteFile(filepath.Join(settings.Files.SamplesDataPath, samplesSpamFile+".loaded"),
			[]byte("old spam"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(settings.Files.DynamicDataPath, dynamicHamFile+".loaded"),
			[]byte("old ham"), 0o600))

		err = migrateSamples(context.Background(), settings, store)
		require.NoError(t, err)

		// verify old files untouched
		data, err := os.ReadFile(filepath.Join(settings.Files.SamplesDataPath, samplesSpamFile+".loaded"))
		require.NoError(t, err)
		assert.Equal(t, "old spam", string(data))

		// verify new files migrated
		_, err = os.Stat(filepath.Join(settings.Files.SamplesDataPath, samplesSpamFile))
		assert.Error(t, err, "original file should be renamed")
	})

	t.Run("partial migration", func(t *testing.T) {
		db, err := engine.NewSqlite(":memory:", "gr1")
		require.NoError(t, err)
		defer db.Close()
		store, err := storage.NewSamples(context.Background(), db)
		require.NoError(t, err)

		// create mix of loaded and unloaded files
		require.NoError(t, os.WriteFile(filepath.Join(settings.Files.SamplesDataPath, samplesSpamFile+".loaded"), []byte("old spam"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(settings.Files.DynamicDataPath, dynamicHamFile), []byte("new ham"), 0o600))

		err = migrateSamples(context.Background(), settings, store)
		require.NoError(t, err)

		// verify only unloaded files migrated
		_, err = os.Stat(filepath.Join(settings.Files.DynamicDataPath, dynamicHamFile))
		require.Error(t, err, "unloaded file should be renamed")
		_, err = os.Stat(filepath.Join(settings.Files.DynamicDataPath, dynamicHamFile+".loaded"))
		require.NoError(t, err)

		s, err := store.Stats(context.Background())
		require.NoError(t, err)
		assert.Equal(t, 0, s.TotalSpam)
		assert.Equal(t, 1, s.TotalHam)
	})

	t.Run("empty files", func(t *testing.T) {
		db, err := engine.NewSqlite(":memory:", "gr1")
		require.NoError(t, err)
		defer db.Close()
		store, err := storage.NewSamples(context.Background(), db)
		require.NoError(t, err)

		require.NoError(t, os.WriteFile(filepath.Join(settings.Files.SamplesDataPath, samplesSpamFile), []byte(""), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(settings.Files.DynamicDataPath, dynamicHamFile), []byte(""), 0o600))

		err = migrateSamples(context.Background(), settings, store)
		assert.NoError(t, err)
	})
}

func Test_migrateDicts(t *testing.T) {
	tmpDir := t.TempDir()
	settings := makeTestSettings()
	settings.Files.SamplesDataPath = tmpDir
	settings.InstanceID = "gr1"

	t.Run("nil dictionary", func(t *testing.T) {
		err := migrateDicts(context.Background(), settings, nil)
		assert.Error(t, err)
	})

	t.Run("full migration", func(t *testing.T) {
		db, err := engine.NewSqlite(":memory:", "gr1")
		require.NoError(t, err)
		defer db.Close()
		dict, err := storage.NewDictionary(context.Background(), db)
		require.NoError(t, err)

		// create new files for migration
		require.NoError(t, os.WriteFile(filepath.Join(settings.Files.SamplesDataPath, stopWordsFile),
			[]byte("stop1\nstop2\nstop3"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(settings.Files.SamplesDataPath, excludeTokensFile),
			[]byte("token1\ntoken2"), 0o600))

		err = migrateDicts(context.Background(), settings, dict)
		require.NoError(t, err)

		// verify files renamed and moved correctly
		_, err = os.Stat(filepath.Join(settings.Files.SamplesDataPath, stopWordsFile))
		require.Error(t, err, "original file should be renamed")
		_, err = os.Stat(filepath.Join(settings.Files.SamplesDataPath, stopWordsFile+".loaded"))
		require.NoError(t, err)

		_, err = os.Stat(filepath.Join(settings.Files.SamplesDataPath, excludeTokensFile))
		require.Error(t, err, "original file should be renamed")
		_, err = os.Stat(filepath.Join(settings.Files.SamplesDataPath, excludeTokensFile+".loaded"))
		require.NoError(t, err)

		// verify data imported correctly
		s, err := dict.Stats(context.Background())
		require.NoError(t, err)
		assert.Equal(t, 3, s.TotalStopPhrases)
		assert.Equal(t, 2, s.TotalIgnoredWords)
	})

	t.Run("already migrated", func(t *testing.T) {
		db, err := engine.NewSqlite(":memory:", "gr1")
		require.NoError(t, err)
		defer db.Close()
		dict, err := storage.NewDictionary(context.Background(), db)
		require.NoError(t, err)

		// create already loaded files
		require.NoError(t, os.WriteFile(filepath.Join(settings.Files.SamplesDataPath, stopWordsFile+".loaded"),
			[]byte("old stop1\nold stop2"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(settings.Files.SamplesDataPath, excludeTokensFile+".loaded"),
			[]byte("old token1"), 0o600))

		// create new files
		require.NoError(t, os.WriteFile(filepath.Join(settings.Files.SamplesDataPath, stopWordsFile),
			[]byte("new stop1\nnew stop2"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(settings.Files.SamplesDataPath, excludeTokensFile),
			[]byte("new token1\nnew token2"), 0o600))

		err = migrateDicts(context.Background(), settings, dict)
		require.NoError(t, err)

		// verify import happened correctly
		s, err := dict.Stats(context.Background())
		require.NoError(t, err)
		assert.Equal(t, 2, s.TotalStopPhrases)
		assert.Equal(t, 2, s.TotalIgnoredWords)

		// verify old files overwritten
		data, err := os.ReadFile(filepath.Join(settings.Files.SamplesDataPath, stopWordsFile+".loaded"))
		require.NoError(t, err)
		assert.Equal(t, "new stop1\nnew stop2", string(data))
	})

	t.Run("empty files", func(t *testing.T) {
		db, err := engine.NewSqlite(":memory:", "gr1")
		require.NoError(t, err)
		defer db.Close()
		dict, err := storage.NewDictionary(context.Background(), db)
		require.NoError(t, err)

		// create empty files
		require.NoError(t, os.WriteFile(filepath.Join(settings.Files.SamplesDataPath, stopWordsFile), []byte(""), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(settings.Files.SamplesDataPath, excludeTokensFile), []byte(""), 0o600))

		err = migrateDicts(context.Background(), settings, dict)
		require.NoError(t, err)

		// verify stats
		s, err := dict.Stats(context.Background())
		require.NoError(t, err)
		assert.Equal(t, 0, s.TotalStopPhrases)
		assert.Equal(t, 0, s.TotalIgnoredWords)
	})

	t.Run("partial migration", func(t *testing.T) {
		db, err := engine.NewSqlite(":memory:", "gr1")
		require.NoError(t, err)
		defer db.Close()
		dict, err := storage.NewDictionary(context.Background(), db)
		require.NoError(t, err)

		// create mix of loaded and unloaded files
		require.NoError(t, os.WriteFile(filepath.Join(settings.Files.SamplesDataPath, stopWordsFile+".loaded"),
			[]byte("old stop1\nold stop2"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(settings.Files.SamplesDataPath, excludeTokensFile),
			[]byte("token1\ntoken2"), 0o600))

		err = migrateDicts(context.Background(), settings, dict)
		require.NoError(t, err)

		// verify only unloaded file migrated
		_, err = os.Stat(filepath.Join(settings.Files.SamplesDataPath, excludeTokensFile))
		require.Error(t, err, "unloaded file should be renamed")
		_, err = os.Stat(filepath.Join(settings.Files.SamplesDataPath, excludeTokensFile+".loaded"))
		require.NoError(t, err)

		// verify stats reflect only migrated data
		s, err := dict.Stats(context.Background())
		require.NoError(t, err)
		assert.Equal(t, 0, s.TotalStopPhrases)
		assert.Equal(t, 2, s.TotalIgnoredWords)
	})

	// regression for #491: a dictionary file delivered again unchanged wiped edits made in the web UI
	t.Run("unchanged file appears again", func(t *testing.T) {
		dir := t.TempDir()
		st := makeTestSettings()
		st.Files.SamplesDataPath = dir
		db, err := engine.NewSqlite(":memory:", "gr1")
		require.NoError(t, err)
		defer db.Close()
		dict, err := storage.NewDictionary(context.Background(), db)
		require.NoError(t, err)

		stopFile := filepath.Join(dir, stopWordsFile)
		require.NoError(t, os.WriteFile(stopFile, []byte("stop1\nstop2"), 0o600))
		require.NoError(t, migrateDicts(context.Background(), st, dict))
		require.NoError(t, dict.Add(context.Background(), storage.DictionaryTypeStopPhrase, "added in ui"))

		require.NoError(t, os.WriteFile(stopFile, []byte("stop1\nstop2"), 0o600))
		require.NoError(t, migrateDicts(context.Background(), st, dict))

		phrases, err := dict.Read(context.Background(), storage.DictionaryTypeStopPhrase)
		require.NoError(t, err)
		assert.ElementsMatch(t, []string{"stop1", "stop2", "added in ui"}, phrases)
		_, err = os.Stat(stopFile)
		require.ErrorIs(t, err, os.ErrNotExist)
		_, err = os.Stat(stopFile + ".loaded")
		require.NoError(t, err)
	})

	t.Run("unchanged exclude tokens file appears again", func(t *testing.T) {
		dir := t.TempDir()
		st := makeTestSettings()
		st.Files.SamplesDataPath = dir
		db, err := engine.NewSqlite(":memory:", "gr1")
		require.NoError(t, err)
		defer db.Close()
		dict, err := storage.NewDictionary(context.Background(), db)
		require.NoError(t, err)

		excludeFile := filepath.Join(dir, excludeTokensFile)
		require.NoError(t, os.WriteFile(excludeFile, []byte("token1\ntoken2"), 0o600))
		require.NoError(t, migrateDicts(context.Background(), st, dict))
		require.NoError(t, dict.Add(context.Background(), storage.DictionaryTypeIgnoredWord, "added in ui"))

		require.NoError(t, os.WriteFile(excludeFile, []byte("token1\ntoken2"), 0o600))
		require.NoError(t, migrateDicts(context.Background(), st, dict))

		words, err := dict.Read(context.Background(), storage.DictionaryTypeIgnoredWord)
		require.NoError(t, err)
		assert.ElementsMatch(t, []string{"token1", "token2", "added in ui"}, words)
	})

	t.Run("unchanged file imported when only the other type has entries", func(t *testing.T) {
		dir := t.TempDir()
		st := makeTestSettings()
		st.Files.SamplesDataPath = dir
		db, err := engine.NewSqlite(":memory:", "gr1")
		require.NoError(t, err)
		defer db.Close()
		dict, err := storage.NewDictionary(context.Background(), db)
		require.NoError(t, err)
		require.NoError(t, dict.Add(context.Background(), storage.DictionaryTypeStopPhrase, "stop1"))

		excludeFile := filepath.Join(dir, excludeTokensFile)
		require.NoError(t, os.WriteFile(excludeFile+".loaded", []byte("token1\ntoken2"), 0o600))
		require.NoError(t, os.WriteFile(excludeFile, []byte("token1\ntoken2"), 0o600))
		require.NoError(t, migrateDicts(context.Background(), st, dict))

		words, err := dict.Read(context.Background(), storage.DictionaryTypeIgnoredWord)
		require.NoError(t, err)
		assert.ElementsMatch(t, []string{"token1", "token2"}, words)
	})

	t.Run("unchanged file imported into empty dictionary", func(t *testing.T) {
		dir := t.TempDir()
		st := makeTestSettings()
		st.Files.SamplesDataPath = dir
		db, err := engine.NewSqlite(":memory:", "gr1")
		require.NoError(t, err)
		defer db.Close()
		dict, err := storage.NewDictionary(context.Background(), db)
		require.NoError(t, err)

		excludeFile := filepath.Join(dir, excludeTokensFile)
		require.NoError(t, os.WriteFile(excludeFile+".loaded", []byte("token1\ntoken2"), 0o600))
		require.NoError(t, os.WriteFile(excludeFile, []byte("token1\ntoken2"), 0o600))
		require.NoError(t, migrateDicts(context.Background(), st, dict))

		words, err := dict.Read(context.Background(), storage.DictionaryTypeIgnoredWord)
		require.NoError(t, err)
		assert.ElementsMatch(t, []string{"token1", "token2"}, words)
	})
}

func TestBackupDB(t *testing.T) {
	// helper functions
	fileSize := func(t *testing.T, path string) int64 {
		t.Helper()
		info, err := os.Stat(path)
		require.NoError(t, err)
		return info.Size()
	}

	readFile := func(t *testing.T, path string) string {
		t.Helper()
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		return string(data)
	}

	t.Run("no backup if max 0", func(t *testing.T) {
		dir := t.TempDir()
		dbFile := filepath.Join(dir, "test.db")
		require.NoError(t, os.WriteFile(dbFile, []byte("test data"), 0o600))

		err := backupDB(dbFile, "v1", 0)
		require.NoError(t, err)
		files, err := filepath.Glob(dbFile + ".*")
		require.NoError(t, err)
		require.Empty(t, files)
	})

	t.Run("skip existing backup", func(t *testing.T) {
		dir := t.TempDir()
		dbFile := filepath.Join(dir, "test.db")
		require.NoError(t, os.WriteFile(dbFile, []byte("test data"), 0o600))

		backupFile := dbFile + ".master-123-20250108T00:01:26"
		require.NoError(t, os.WriteFile(backupFile, []byte("old backup"), 0o600))
		origSize := fileSize(t, backupFile)

		err := backupDB(dbFile, "master-123-20250108T00:01:26", 1)
		require.NoError(t, err)

		newSize := fileSize(t, backupFile)
		require.Equal(t, origSize, newSize, "backup file should not be modified")
	})

	t.Run("make new backup and cleanup", func(t *testing.T) {
		dir := t.TempDir()
		dbFile := filepath.Join(dir, "test.db")
		require.NoError(t, os.WriteFile(dbFile, []byte("test data"), 0o600))

		// create some old backups
		oldBackups := []string{
			"master-111-20250108T00:01:26",
			"master-222-20250108T00:02:26",
			"master-333-20250108T00:03:26",
		}
		for _, v := range oldBackups {
			require.NoError(t, os.WriteFile(dbFile+"."+v, []byte("old"), 0o600))
		}

		// make new backup with maxBackups=2
		newVer := "master-444-20250108T00:04:26"
		err := backupDB(dbFile, newVer, 2)
		require.NoError(t, err)

		// check files
		files, err := filepath.Glob(dbFile + ".*")
		require.NoError(t, err)
		require.Len(t, files, 2)

		// verify correct files remain (2 newest)
		sort.Strings(files) // sort for stable test
		for _, f := range files {
			base := filepath.Base(f)
			require.True(t, strings.HasSuffix(base, oldBackups[2]) || strings.HasSuffix(base, newVer),
				"unexpected file: %s", base)
		}

		content := readFile(t, dbFile+"."+newVer)
		require.Equal(t, "test data", content)
	})

	t.Run("mixed_formats", func(t *testing.T) {
		dir := t.TempDir()
		dbFile := filepath.Join(dir, "test.db")
		require.NoError(t, os.WriteFile(dbFile, []byte("test data"), 0o600))

		// make older files with version suffix
		require.NoError(t, os.WriteFile(dbFile+".master-aaa-20250101T12:00:00", []byte("1"), 0o600))
		require.NoError(t, os.WriteFile(dbFile+".master-bbb-20250101T13:00:00", []byte("2"), 0o600))

		// make normal files dated between versioned ones
		testTime := time.Date(2025, 1, 1, 12, 30, 0, 0, time.Local)
		require.NoError(t, os.WriteFile(dbFile+".backup1", []byte("3"), 0o600))
		require.NoError(t, os.Chtimes(dbFile+".backup1", testTime, testTime))

		// make new backup, should keep only 3 newest files
		err := backupDB(dbFile, "master-ccc-20250101T14:00:00", 3)
		require.NoError(t, err)

		// check remaining files
		files, err := filepath.Glob(dbFile + ".*")
		require.NoError(t, err)
		require.Len(t, files, 3)

		// verify we have the three newest files by checking their names
		foundFiles := make(map[string]bool)
		for _, f := range files {
			foundFiles[filepath.Base(f)] = true
			t.Logf("found file: %s", filepath.Base(f))
		}

		require.True(t, foundFiles["test.db.master-ccc-20250101T14:00:00"], "newest versioned backup")
		require.True(t, foundFiles["test.db.master-bbb-20250101T13:00:00"], "middle versioned backup")
		require.True(t, foundFiles["test.db.backup1"], "normal backup with mod time in between")

		// and oldest versioned backup should be removed
		_, err = os.Stat(dbFile + ".master-aaa-20250101T12:00:00")
		require.True(t, os.IsNotExist(err), "oldest versioned file should be gone")
	})

	t.Run("version with dots", func(t *testing.T) {
		dir := t.TempDir()
		dbFile := filepath.Join(dir, "test.db")
		require.NoError(t, os.WriteFile(dbFile, []byte("test data"), 0o600))

		version := "master-123-1.2.3-20250108T00:01:26"
		err := backupDB(dbFile, version, 1)
		require.NoError(t, err)

		expectedBackup := dbFile + "." + strings.ReplaceAll(version, ".", "_")
		_, err = os.Stat(expectedBackup)
		require.NoError(t, err)

		content := readFile(t, expectedBackup)
		require.Equal(t, "test data", content)

		require.Contains(t, expectedBackup, "master-123-1_2_3-20250108T00:01:26")
		require.NotContains(t, expectedBackup, "master-123-1.2.3-20250108T00:01:26")
	})

	t.Run("backup with no db file", func(t *testing.T) {
		dir := t.TempDir()
		nonExistentFile := filepath.Join(dir, "non-existent.db")
		err := backupDB(nonExistentFile, "v1", 1)
		require.NoError(t, err)
	})
}

// integration test: verifies the end-to-end flow through activateServer
// produces a non-empty bcrypt hash on settings.Server.AuthHash when both DB
// and CLI start out empty. Uses execute() because activateServer needs a
// fully constructed bot.SpamFilter, locator and DB engine — replicating that
// setup directly is more brittle than reusing the production wiring.
func Test_activateServerEmptyAuthGeneratesBcryptHash(t *testing.T) {
	settings := makeTestSettings()
	settings.Server.Enabled = true
	settings.Server.ListenAddr = ":9991"
	settings.Server.AuthHash = ""
	settings.Transient.WebAuthPasswd = ""
	settings.Transient.AuthFromCLI = false
	settings.InstanceID = "gr1"
	settings.Transient.DataBaseURL = fmt.Sprintf("sqlite://%s", path.Join(t.TempDir(), "tg-spam.db"))
	settings.Files.SamplesDataPath = t.TempDir()
	settings.Files.DynamicDataPath = t.TempDir()
	require.NoError(t, os.WriteFile(path.Join(settings.Files.SamplesDataPath, "spam-samples.txt"), []byte("spam1\n"), 0o644))
	require.NoError(t, os.WriteFile(path.Join(settings.Files.SamplesDataPath, "ham-samples.txt"), []byte("ham1\n"), 0o644))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		execErr := execute(ctx, settings, nil)
		assert.NoError(t, execErr)
		close(done)
	}()

	require.Eventually(t, func() bool {
		resp, getErr := http.Get("http://localhost:9991/ping")
		if getErr != nil {
			return false
		}
		defer resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}, time.Second*5, time.Millisecond*100, "server did not start")

	cancel()
	<-done

	assert.NotEmpty(t, settings.Server.AuthHash, "auto-auth fallback should have populated AuthHash with a bcrypt hash")
	assert.True(t, strings.HasPrefix(settings.Server.AuthHash, "$2a$") || strings.HasPrefix(settings.Server.AuthHash, "$2b$"),
		"AuthHash should be a bcrypt hash (got %q)", settings.Server.AuthHash)
}

func TestREADMEAllOptionsMatchesHelp(t *testing.T) {
	// guards drift between CLI flags/env vars and the "All Application Options"
	// block in README.md. parses options struct via go-flags to enumerate every
	// long flag and env var, then asserts each appears in the README block.
	// also verifies the trailing "Available commands" section is present.

	readmeBytes, err := os.ReadFile("../README.md")
	require.NoError(t, err)
	readme := string(readmeBytes)

	// extract the fenced "All Application Options" code block
	const headerMarker = "## All Application Options"
	headerIdx := strings.Index(readme, headerMarker)
	require.NotEqual(t, -1, headerIdx, "README must contain ## All Application Options heading")

	tail := readme[headerIdx+len(headerMarker):]
	openIdx := strings.Index(tail, "```")
	require.NotEqual(t, -1, openIdx, "README must contain a fenced code block after All Application Options")
	tail = tail[openIdx+3:]
	closeIdx := strings.Index(tail, "```")
	require.NotEqual(t, -1, closeIdx, "README options code block must be closed")
	optionsBlock := tail[:closeIdx]

	// build parser identical to main() so option enumeration matches help output
	var opts options
	parser := flags.NewParser(&opts, flags.PrintErrors|flags.PassDoubleDash|flags.HelpFlag)
	parser.SubcommandsOptional = true
	_, err = parser.AddCommand("save-config", "Save current configuration to database",
		"Saves all current settings to the database for future use with --confdb", &struct{}{})
	require.NoError(t, err)

	// walk all groups recursively and collect flags + env vars
	var (
		flagNames = map[string]string{} // long name -> namespace path for diagnostics
		envVars   = map[string]string{}
		groups    []string // group short descriptions used as section headers in help
	)
	var walk func(g *flags.Group, namePrefix, envPrefix string)
	walk = func(g *flags.Group, namePrefix, envPrefix string) {
		if g.Hidden {
			return
		}
		for _, opt := range g.Options() {
			if opt.Hidden || opt.LongName == "" {
				continue
			}
			fullName := opt.LongName
			if namePrefix != "" {
				fullName = namePrefix + "." + opt.LongName
			}
			flagNames["--"+fullName] = fullName
			if opt.EnvDefaultKey != "" {
				envKey := opt.EnvDefaultKey
				if envPrefix != "" {
					envKey = envPrefix + "_" + envKey
				}
				envVars["[$"+envKey+"]"] = fullName
			}
		}
		for _, sub := range g.Groups() {
			if sub.Hidden {
				continue
			}
			subNamePrefix := namePrefix
			if sub.Namespace != "" {
				if subNamePrefix == "" {
					subNamePrefix = sub.Namespace
				} else {
					subNamePrefix = subNamePrefix + "." + sub.Namespace
				}
			}
			subEnvPrefix := envPrefix
			if sub.EnvNamespace != "" {
				if subEnvPrefix == "" {
					subEnvPrefix = sub.EnvNamespace
				} else {
					subEnvPrefix = subEnvPrefix + "_" + sub.EnvNamespace
				}
			}
			if sub.ShortDescription != "" && sub.Namespace != "" {
				groups = append(groups, sub.ShortDescription+":")
			}
			walk(sub, subNamePrefix, subEnvPrefix)
		}
	}
	walk(parser.Group, "", "")

	// every long flag must appear in the README options block
	for flag := range flagNames {
		assert.Contains(t, optionsBlock, flag, "README All Application Options block missing flag %s", flag)
	}

	// every env var must appear in the README options block
	for env := range envVars {
		assert.Contains(t, optionsBlock, env, "README All Application Options block missing env var %s", env)
	}

	// each group header (e.g. "telegram:", "openai:") must be present
	for _, header := range groups {
		assert.Contains(t, optionsBlock, header, "README options block missing group header %q", header)
	}

	// available commands block must include save-config
	require.Contains(t, optionsBlock, "Available commands:",
		`README options block must include "Available commands:" section`)
	require.Regexp(t, `(?m)^\s+save-config\s+Save current configuration to database`,
		optionsBlock, "README options block must list save-config command")

	// reverse direction: catch stale entries in README that no longer exist as flags.
	// extract every "--<long-name>" token from the options block (not in code spans
	// inside descriptions) and assert each is a known flag.
	flagPattern := regexp.MustCompile(`(?m)^\s+(--[a-zA-Z][a-zA-Z0-9.-]*)`)
	for _, match := range flagPattern.FindAllStringSubmatch(optionsBlock, -1) {
		token := match[1]
		assert.Contains(t, flagNames, token,
			"README options block lists flag %s that is not defined in options struct", token)
	}
}

func TestOptions_ConvertFromEnv(t *testing.T) {
	tests := []struct {
		name    string
		env     string
		args    []string
		want    string
		wantErr bool
	}{
		{name: "env not set uses default", want: "enabled"},
		{name: "env sets disabled", env: "disabled", want: "disabled"},
		{name: "env sets only", env: "only", want: "only"},
		{name: "flag overrides env", env: "disabled", args: []string{"--convert=only"}, want: "only"},
		{name: "invalid env value rejected", env: "1", wantErr: true},
		{name: "flag overrides invalid env value", env: "1", args: []string{"--convert=disabled"}, want: "disabled"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("CONVERT", tt.env)
			if tt.env == "" {
				require.NoError(t, os.Unsetenv("CONVERT"))
			}
			var opts options
			_, err := flags.NewParser(&opts, flags.PassDoubleDash|flags.HelpFlag).ParseArgs(tt.args)
			if tt.wantErr {
				require.ErrorContains(t, err, "for option `--convert'")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, opts.Convert)
		})
	}
}

func Test_makeDetectorJev(t *testing.T) {
	jevSettings := func() *config.Settings {
		s := makeTestSettings()
		s.Jev.Token = "jev-token"
		s.Jev.Question = "Is `message` spam?"
		s.Jev.CriteriaSpam = "promotes"
		s.Jev.CriteriaHam = "conversation"
		s.Jev.Threshold = 0.3
		s.Jev.Veto = true
		s.Jev.HistorySize = 5
		return s
	}

	t.Run("enabled by token", func(t *testing.T) {
		res := makeDetector(jevSettings())
		require.NotNil(t, res)
		assert.True(t, res.JevVeto)
		assert.Equal(t, 5, res.JevHistorySize)
	})

	t.Run("gibberish threshold reaches the jev request", func(t *testing.T) {
		var body []byte
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ = io.ReadAll(r.Body)
			_, _ = w.Write([]byte(`{"answers":{"spam":{"type":"noul","noul":0.1},"gibberish":{"type":"noul","noul":0.9}}}`))
		}))
		defer ts.Close()

		s := jevSettings()
		s.Jev.Veto = false // in veto mode a ham base verdict never reaches jev
		s.Jev.HistorySize = 0
		s.Jev.APIBase = ts.URL
		s.Jev.GibberishThreshold = 0.5
		require.NoError(t, s.Validate())
		res := makeDetector(s)
		require.NotNil(t, res)

		spam, _ := res.Check(spamcheck.Request{Msg: "dsfg dfgh ewrt xczv dsfh", UserID: "123"})
		assert.True(t, spam)
		assert.Contains(t, string(body), `"gibberish":{"type":"noul"`, "the threshold must reach JevConfig")
	})

	t.Run("apibase alone leaves jev disabled", func(t *testing.T) {
		s := makeTestSettings()
		s.Jev.APIBase = "https://proxy.example/v1"
		s.Jev.Question = "Is `message` spam?"
		s.Jev.CriteriaSpam = "promotes"
		s.Jev.CriteriaHam = "conversation"
		s.Jev.Threshold = 0.3
		require.False(t, s.IsJevEnabled(), "apibase must not enable jev on its own")

		res := makeDetector(s)
		require.NotNil(t, res)
		assert.False(t, res.JevVeto)
	})
}

// a bad jev config cannot reach makeDetector's log.Fatalf because Validate runs first at
// startup (main.go:360); this pins that the two use the same predicate and the same contract
func TestJevBadConfigRejectedBeforeStartup(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*config.Settings)
	}{
		{"zero threshold", func(s *config.Settings) { s.Jev.Threshold = 0 }},
		{"threshold above one", func(s *config.Settings) { s.Jev.Threshold = 2 }},
		{"NaN threshold", func(s *config.Settings) { s.Jev.Threshold = math.NaN() }},
		{"empty question", func(s *config.Settings) { s.Jev.Question = "" }},
		{"empty spam criteria", func(s *config.Settings) { s.Jev.CriteriaSpam = "" }},
		{"empty ham criteria", func(s *config.Settings) { s.Jev.CriteriaHam = "" }},
		{"negative max symbols", func(s *config.Settings) { s.Jev.MaxSymbolsRequest = -1 }},
		{"gibberish threshold above one", func(s *config.Settings) { s.Jev.GibberishThreshold = 1.5 }},
		{"NaN gibberish threshold", func(s *config.Settings) { s.Jev.GibberishThreshold = math.NaN() }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := makeTestSettings()
			s.Jev.Token = "t"
			s.Jev.Question = "Is `message` spam?"
			s.Jev.CriteriaSpam = "promotes"
			s.Jev.CriteriaHam = "conversation"
			s.Jev.Threshold = 0.3
			tt.mutate(s)
			require.Error(t, s.Validate(), "startup validation must reject this before makeDetector runs")
		})
	}
}

func TestCollectMaskedSecrets(t *testing.T) {
	t.Run("every provider token is masked", func(t *testing.T) {
		s := makeTestSettings()
		s.Telegram.Token = "tg-secret"
		s.OpenAI.Token = "openai-secret"
		s.Gemini.Token = "gemini-secret"
		s.Jev.Token = "jev-secret"
		s.CAS.Token = "cas-secret"
		s.Server.AuthHash = "hash-secret"

		masked := collectMaskedSecrets(s)
		assert.Contains(t, masked, "cas-secret")
		assert.Contains(t, masked, "tg-secret")
		assert.Contains(t, masked, "openai-secret")
		assert.Contains(t, masked, "gemini-secret")
		assert.Contains(t, masked, "jev-secret")
		assert.Contains(t, masked, "hash-secret")
	})

	t.Run("empty tokens are skipped", func(t *testing.T) {
		s := makeTestSettings()
		s.Jev.Token = "jev-secret"
		masked := collectMaskedSecrets(s)
		assert.Contains(t, masked, "jev-secret")
		assert.NotContains(t, masked, "")
	})

	t.Run("auto web password is not masked because it is printed", func(t *testing.T) {
		s := makeTestSettings()
		s.Transient.WebAuthPasswd = "auto"
		assert.NotContains(t, collectMaskedSecrets(s), "auto")

		s.Transient.WebAuthPasswd = "chosen-password"
		assert.Contains(t, collectMaskedSecrets(s), "chosen-password")
	})
}

// pins the ordering regression: lgr replaces secrets sequentially, so an encrypt key that is a
// prefix of the web password must be masked after it or the password's tail survives in the log
func TestCollectMaskedSecrets_OverlappingSecretsFullyRedacted(t *testing.T) {
	const (
		encryptKey = "synthetic-overlap-master-key"
		webPasswd  = encryptKey + "-K8r9"
	)

	s := makeTestSettings()
	s.Transient.ConfigDBEncryptKey = encryptKey
	s.Transient.WebAuthPasswd = webPasswd

	secrets := collectMaskedSecrets(s)
	keyIdx := slices.Index(secrets, encryptKey)
	passIdx := slices.Index(secrets, webPasswd)
	require.NotEqual(t, -1, keyIdx)
	require.NotEqual(t, -1, passIdx)
	assert.Less(t, passIdx, keyIdx, "the longer overlapping secret must be masked first")

	// run it through the real logger, since the ordering only matters via lgr's sequential replace
	buf := &bytes.Buffer{}
	lg := lgr.New(lgr.Out(buf), lgr.Secret(secrets...))
	lg.Logf("web=%s key=%s", webPasswd, encryptKey)

	assert.NotContains(t, buf.String(), "K8r9", "the password tail must not survive redaction")
	assert.NotContains(t, buf.String(), encryptKey)
}
