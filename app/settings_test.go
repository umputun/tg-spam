package main

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/tg-spam/app/config"
	"github.com/umputun/tg-spam/app/storage/engine"
)

func TestApplyCLIOverrides(t *testing.T) {
	defaults, err := defaultSettingsTemplate()
	require.NoError(t, err)

	// newDefaultOpts returns options pre-populated with CLI struct-tag defaults,
	// matching the state go-flags would produce after parsing argv with no flags.
	newDefaultOpts := func(t *testing.T) options {
		t.Helper()
		var o options
		require.NoError(t, applyStructTagDefaults(reflect.ValueOf(&o).Elem()))
		return o
	}

	makeOpts := func(t *testing.T, passwd, hash string) options {
		t.Helper()
		o := newDefaultOpts(t)
		o.Server.AuthPasswd = passwd
		o.Server.AuthHash = hash
		return o
	}

	tests := []struct {
		name            string
		settings        config.Settings
		opts            options
		expectedPasswd  string
		expectedHash    string
		expectedFromCLI bool
	}{
		{
			name: "override auth password when not default",
			settings: config.Settings{
				Server:    config.ServerSettings{AuthHash: "existing-hash"},
				Transient: config.TransientSettings{WebAuthPasswd: "old-password"},
			},
			opts:            makeOpts(t, "new-password", ""),
			expectedPasswd:  "new-password",
			expectedHash:    "", // hash should be cleared
			expectedFromCLI: true,
		},
		{
			name: "override auth hash when explicitly provided",
			settings: config.Settings{
				Server:    config.ServerSettings{AuthHash: "old-hash"},
				Transient: config.TransientSettings{WebAuthPasswd: "password"},
			},
			opts:            makeOpts(t, "auto", "$2a$10$newHashFromCLI"),
			expectedPasswd:  "", // password should be cleared
			expectedHash:    "$2a$10$newHashFromCLI",
			expectedFromCLI: true,
		},
		{
			name: "no override when using default values",
			settings: config.Settings{
				Server:    config.ServerSettings{AuthHash: "existing-hash"},
				Transient: config.TransientSettings{WebAuthPasswd: "existing-password"},
			},
			opts:            makeOpts(t, "auto", ""),
			expectedPasswd:  "existing-password",
			expectedHash:    "existing-hash",
			expectedFromCLI: false,
		},
		{
			name: "hash takes precedence when both provided",
			settings: config.Settings{
				Server:    config.ServerSettings{AuthHash: "old-hash"},
				Transient: config.TransientSettings{WebAuthPasswd: "old-password"},
			},
			opts:            makeOpts(t, "cli-password", "$2a$10$cliHash"),
			expectedPasswd:  "", // password cleared because hash takes precedence
			expectedHash:    "$2a$10$cliHash",
			expectedFromCLI: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// make a copy of settings to avoid modifying the test case
			settingsCopy := tt.settings
			applyCLIOverrides(&settingsCopy, tt.opts, defaults)

			assert.Equal(t, tt.expectedPasswd, settingsCopy.Transient.WebAuthPasswd,
				"WebAuthPasswd should match expected value")
			assert.Equal(t, tt.expectedHash, settingsCopy.Server.AuthHash,
				"AuthHash should match expected value")
			assert.Equal(t, tt.expectedFromCLI, settingsCopy.Transient.AuthFromCLI,
				"AuthFromCLI should match expected value")
		})
	}

	t.Run("dry flag preserves DB value when CLI default", func(t *testing.T) {
		// dry=true persisted in DB must survive startup when --dry is not passed
		settings := config.Settings{Dry: true}
		opts := newDefaultOpts(t)
		applyCLIOverrides(&settings, opts, defaults)
		assert.True(t, settings.Dry, "DB Dry=true must not be clobbered by CLI default")
	})

	t.Run("dry flag CLI true overrides DB false", func(t *testing.T) {
		settings := config.Settings{Dry: false}
		opts := newDefaultOpts(t)
		opts.Dry = true
		applyCLIOverrides(&settings, opts, defaults)
		assert.True(t, settings.Dry, "CLI --dry must override DB Dry=false")
	})

	t.Run("telegram token CLI overrides DB value", func(t *testing.T) {
		settings := config.Settings{Telegram: config.TelegramSettings{Token: "db-token"}}
		opts := newDefaultOpts(t)
		opts.Telegram.Token = "cli-token"
		applyCLIOverrides(&settings, opts, defaults)
		assert.Equal(t, "cli-token", settings.Telegram.Token, "CLI telegram token must override DB value")
	})

	t.Run("empty telegram CLI token preserves DB value", func(t *testing.T) {
		settings := config.Settings{Telegram: config.TelegramSettings{Token: "db-token"}}
		opts := newDefaultOpts(t)
		applyCLIOverrides(&settings, opts, defaults)
		assert.Equal(t, "db-token", settings.Telegram.Token, "DB telegram token must survive when CLI is empty")
	})

	t.Run("openai token CLI overrides DB value", func(t *testing.T) {
		settings := config.Settings{OpenAI: config.OpenAISettings{Token: "db-openai"}}
		opts := newDefaultOpts(t)
		opts.OpenAI.Token = "cli-openai"
		applyCLIOverrides(&settings, opts, defaults)
		assert.Equal(t, "cli-openai", settings.OpenAI.Token, "CLI openai token must override DB value")
	})

	t.Run("gemini token CLI overrides DB value", func(t *testing.T) {
		settings := config.Settings{Gemini: config.GeminiSettings{Token: "db-gemini"}}
		opts := newDefaultOpts(t)
		opts.Gemini.Token = "cli-gemini"
		applyCLIOverrides(&settings, opts, defaults)
		assert.Equal(t, "cli-gemini", settings.Gemini.Token, "CLI gemini token must override DB value")
	})

	t.Run("cas token CLI overrides DB value and is recorded", func(t *testing.T) {
		settings := config.Settings{CAS: config.CASSettings{Token: "db-cas"}}
		opts := newDefaultOpts(t)
		opts.CAS.Token = "cli-cas"
		applyCLIOverrides(&settings, opts, defaults)
		assert.Equal(t, "cli-cas", settings.CAS.Token)
		assert.Equal(t, []string{config.FieldCASToken}, settings.Transient.CredentialsFromCLI)
	})

	t.Run("empty cas token CLI keeps DB value", func(t *testing.T) {
		settings := config.Settings{CAS: config.CASSettings{Token: "db-cas"}}
		applyCLIOverrides(&settings, newDefaultOpts(t), defaults)
		assert.Equal(t, "db-cas", settings.CAS.Token)
		assert.Empty(t, settings.Transient.CredentialsFromCLI)
	})

	t.Run("cli credentials are recorded, empty ones are not", func(t *testing.T) {
		settings := config.Settings{OpenAI: config.OpenAISettings{Token: "db-openai"}}
		opts := newDefaultOpts(t)
		opts.Telegram.Token = "cli-telegram"
		opts.Jev.Token = "cli-jev"
		applyCLIOverrides(&settings, opts, defaults)
		assert.Equal(t, []string{config.FieldTelegramToken, config.FieldJevToken}, settings.Transient.CredentialsFromCLI)
		assert.Equal(t, "cli-jev", settings.Jev.Token)
		assert.Equal(t, "db-openai", settings.OpenAI.Token)
	})

	t.Run("cli auth flags record the auth hash once", func(t *testing.T) {
		settings := config.Settings{}
		applyCLIOverrides(&settings, makeOpts(t, "cli-password", "cli-hash"), defaults)
		assert.Equal(t, []string{config.FieldServerAuthHash}, settings.Transient.CredentialsFromCLI)
	})

	t.Run("cli auth password alone records the auth hash", func(t *testing.T) {
		settings := config.Settings{}
		applyCLIOverrides(&settings, makeOpts(t, "cli-password", ""), defaults)
		assert.Equal(t, []string{config.FieldServerAuthHash}, settings.Transient.CredentialsFromCLI)
	})

	t.Run("cli auth hash alone records the auth hash", func(t *testing.T) {
		settings := config.Settings{}
		applyCLIOverrides(&settings, makeOpts(t, "auto", "cli-hash"), defaults) // "auto" is the default password
		assert.Equal(t, []string{config.FieldServerAuthHash}, settings.Transient.CredentialsFromCLI)
	})

	t.Run("auto-generated auth is not recorded as a cli credential", func(t *testing.T) {
		settings := config.Settings{Server: config.ServerSettings{Enabled: true}}
		applyCLIOverrides(&settings, newDefaultOpts(t), defaults)
		applyAutoAuthFallback(&settings)
		assert.True(t, settings.Transient.AuthFromCLI, "fallback still keeps the hash across reloads")
		assert.Empty(t, settings.Transient.CredentialsFromCLI)
	})

	t.Run("ListenAddr non-default overrides DB", func(t *testing.T) {
		settings := config.Settings{Server: config.ServerSettings{ListenAddr: ":9090"}}
		opts := newDefaultOpts(t)
		opts.Server.ListenAddr = ":7070"
		applyCLIOverrides(&settings, opts, defaults)
		assert.Equal(t, ":7070", settings.Server.ListenAddr, "explicit CLI listen address must override DB value")
	})

	t.Run("ListenAddr default preserves DB", func(t *testing.T) {
		settings := config.Settings{Server: config.ServerSettings{ListenAddr: ":9090"}}
		opts := newDefaultOpts(t) // ListenAddr left at the CLI default ":8080"
		applyCLIOverrides(&settings, opts, defaults)
		assert.Equal(t, ":9090", settings.Server.ListenAddr, "DB listen address must survive when CLI uses default")
	})

	t.Run("DynamicDataPath non-default overrides DB", func(t *testing.T) {
		settings := config.Settings{Files: config.FilesSettings{DynamicDataPath: "/db/dynamic"}}
		opts := newDefaultOpts(t)
		opts.Files.DynamicDataPath = "/cli/dynamic"
		applyCLIOverrides(&settings, opts, defaults)
		assert.Equal(t, "/cli/dynamic", settings.Files.DynamicDataPath,
			"explicit CLI dynamic data path must override DB value")
	})

	t.Run("DynamicDataPath default preserves DB", func(t *testing.T) {
		settings := config.Settings{Files: config.FilesSettings{DynamicDataPath: "/db/dynamic"}}
		opts := newDefaultOpts(t) // DynamicDataPath left at the CLI default "data"
		applyCLIOverrides(&settings, opts, defaults)
		assert.Equal(t, "/db/dynamic", settings.Files.DynamicDataPath,
			"DB dynamic data path must survive when CLI uses default")
	})

	t.Run("SamplesDataPath non-empty overrides DB", func(t *testing.T) {
		settings := config.Settings{Files: config.FilesSettings{SamplesDataPath: "/db/samples"}}
		opts := newDefaultOpts(t)
		opts.Files.SamplesDataPath = "/cli/samples"
		applyCLIOverrides(&settings, opts, defaults)
		assert.Equal(t, "/cli/samples", settings.Files.SamplesDataPath,
			"explicit CLI samples data path must override DB value")
	})

	t.Run("SamplesDataPath empty preserves DB", func(t *testing.T) {
		settings := config.Settings{Files: config.FilesSettings{SamplesDataPath: "/db/samples"}}
		opts := newDefaultOpts(t) // SamplesDataPath has no default tag, stays empty when CLI omits it
		applyCLIOverrides(&settings, opts, defaults)
		assert.Equal(t, "/db/samples", settings.Files.SamplesDataPath,
			"DB samples data path must survive when CLI omits the flag")
	})

	// applyOperationalCLIOverrides is the subset reused by POST /config/reload.
	// it must NOT touch credentials/auth — those have a different reload policy.
	t.Run("operational subset does not touch credentials or auth", func(t *testing.T) {
		settings := config.Settings{
			Telegram:  config.TelegramSettings{Token: "db-tg"},
			OpenAI:    config.OpenAISettings{Token: "db-openai"},
			Gemini:    config.GeminiSettings{Token: "db-gemini"},
			Server:    config.ServerSettings{AuthHash: "db-hash"},
			Transient: config.TransientSettings{WebAuthPasswd: "db-passwd"},
		}
		opts := newDefaultOpts(t)
		opts.Telegram.Token = "cli-tg"
		opts.OpenAI.Token = "cli-openai"
		opts.Gemini.Token = "cli-gemini"
		opts.Server.AuthPasswd = "cli-passwd"
		opts.Server.AuthHash = "cli-hash"

		applyOperationalCLIOverrides(&settings, opts, defaults)

		// none of the credential/auth fields should be touched by the operational subset
		assert.Equal(t, "db-tg", settings.Telegram.Token, "operational subset must not override telegram token")
		assert.Equal(t, "db-openai", settings.OpenAI.Token, "operational subset must not override openai token")
		assert.Equal(t, "db-gemini", settings.Gemini.Token, "operational subset must not override gemini token")
		assert.Equal(t, "db-hash", settings.Server.AuthHash, "operational subset must not override auth hash")
		assert.Equal(t, "db-passwd", settings.Transient.WebAuthPasswd,
			"operational subset must not override web auth password")
		assert.False(t, settings.Transient.AuthFromCLI, "operational subset must not flip AuthFromCLI")
	})

	t.Run("operational subset reapplies dry/listen/paths", func(t *testing.T) {
		// the closure passed to webapi.Config.ReloadNormalize calls
		// applyOperationalCLIOverrides; verify all four operational knobs land
		settings := config.Settings{
			Dry:    false,
			Server: config.ServerSettings{ListenAddr: ":8080"},
			Files:  config.FilesSettings{DynamicDataPath: "data", SamplesDataPath: "/db/samples"},
		}
		opts := newDefaultOpts(t)
		opts.Dry = true
		opts.Server.ListenAddr = ":9999"
		opts.Files.DynamicDataPath = "/cli/dynamic"
		opts.Files.SamplesDataPath = "/cli/samples"

		applyOperationalCLIOverrides(&settings, opts, defaults)

		assert.True(t, settings.Dry)
		assert.Equal(t, ":9999", settings.Server.ListenAddr)
		assert.Equal(t, "/cli/dynamic", settings.Files.DynamicDataPath)
		assert.Equal(t, "/cli/samples", settings.Files.SamplesDataPath)
	})
}

func TestOptToSettings(t *testing.T) {
	// build a fully-populated options struct via field assignment to avoid
	// brittle inline struct-type literals that drift with tag changes
	makeFullOpts := func() options {
		var o options
		o.InstanceID = "test-instance"
		o.MinMsgLen = 100
		o.MaxShortMsgCount = 4
		o.MaxEmoji = 5
		o.MinSpamProbability = 0.8
		o.SimilarityThreshold = 0.9
		o.MultiLangWords = 3
		o.ProhibitedLangs = "chinese,cyrillic"
		o.ProhibitedLangsMin = 2
		o.NoSpamReply = true
		o.SuppressJoinMessage = true
		o.ParanoidMode = true
		o.FirstMessagesCount = 10
		o.Training = true
		o.SoftBan = true
		o.Convert = "enabled"
		o.MaxBackups = 5
		o.Dry = true
		o.DataBaseURL = "sqlite://test.db"
		o.StorageTimeout = 30 * time.Second
		o.ConfigDB = true
		o.ConfigDBEncryptKey = "test-key"
		o.Dbg = true
		o.TGDbg = true
		o.AdminGroup = "123456"
		o.DisableAdminSpamForward = true
		o.AdminNoLinks = true
		o.TestingIDs = []int64{1, 2, 3}
		o.SuperUsers = []string{"user1", "user2"}
		o.HistoryDuration = 24 * time.Hour
		o.HistoryMinSize = 100
		o.HistorySize = 1000
		o.AggressiveCleanup = true
		o.AggressiveCleanupLimit = 200

		o.Telegram.Token = "bot-token"
		o.Telegram.Group = "test-group"
		o.Telegram.IdleDuration = 5 * time.Minute
		o.Telegram.Timeout = 30 * time.Second

		o.Logger.Enabled = true
		o.Logger.FileName = "test.log"
		o.Logger.MaxSize = "50M"
		o.Logger.MaxBackups = 5

		o.CAS.API = "https://cas.example.com"
		o.CAS.Timeout = 10 * time.Second
		o.CAS.UserAgent = "test-agent"
		o.CAS.Token = "test-cas-token"

		o.Meta.LinksLimit = 2
		o.Meta.MentionsLimit = 3
		o.Meta.ImageOnly = true
		o.Meta.ImageTextLen = 40
		o.Meta.LinksOnly = true
		o.Meta.MentionOnly = true
		o.Meta.VideosOnly = true
		o.Meta.DocumentsOnly = true
		o.Meta.Sticker = true
		o.Meta.AudiosOnly = true
		o.Meta.Forward = true
		o.Meta.Keyboard = true
		o.Meta.UsernameSymbols = "@#$"
		o.Meta.ContactOnly = true
		o.Meta.Giveaway = true
		o.Meta.ExternalReply = true

		o.OpenAI.Token = "openai-token"
		o.OpenAI.APIBase = "https://custom.api.com"
		o.OpenAI.Veto = true
		o.OpenAI.Prompt = "custom prompt"
		o.OpenAI.CustomPrompts = []string{"/path/to/prompts"}
		o.OpenAI.Model = "gpt-4"
		o.OpenAI.MaxTokensResponse = 2048
		o.OpenAI.MaxTokensRequest = 32000
		o.OpenAI.MaxSymbolsRequest = 5000
		o.OpenAI.RetryCount = 3
		o.OpenAI.HistorySize = 5
		o.OpenAI.ReasoningEffort = "high"
		o.OpenAI.CheckShortMessages = true

		o.Gemini.Token = "gemini-token"
		o.Gemini.Veto = true
		o.Gemini.Prompt = "gemini prompt"
		o.Gemini.CustomPrompts = []string{"/path/to/gprompts"}
		o.Gemini.Model = "gemma-4"
		o.Gemini.MaxTokensResponse = 1500
		o.Gemini.MaxSymbolsRequest = 4096
		o.Gemini.RetryCount = 2
		o.Gemini.HistorySize = 3
		o.Gemini.CheckShortMessages = true

		o.LLM.Consensus = "all"
		o.LLM.RequestTimeout = 45 * time.Second

		o.Delete.JoinMessages = true
		o.Delete.LeaveMessages = true

		o.Duplicates.Threshold = 3
		o.Duplicates.Window = 2 * time.Hour

		o.Report.Enabled = true
		o.Report.Threshold = 4
		o.Report.AutoBanThreshold = 6
		o.Report.RateLimit = 20
		o.Report.RatePeriod = 30 * time.Minute

		o.Warn.Threshold = 3
		o.Warn.Window = 12 * time.Hour

		o.LuaPlugins.Enabled = true
		o.LuaPlugins.PluginsDir = "/custom/plugins"
		o.LuaPlugins.EnabledPlugins = []string{"plugin1", "plugin2"}
		o.LuaPlugins.DynamicReload = true
		o.LuaPlugins.Unrestricted = true

		o.AbnormalSpacing.Enabled = true
		o.AbnormalSpacing.SpaceRatioThreshold = 0.4
		o.AbnormalSpacing.ShortWordRatioThreshold = 0.8
		o.AbnormalSpacing.ShortWordLen = 2
		o.AbnormalSpacing.MinWords = 10

		o.Files.SamplesDataPath = "/samples"
		o.Files.DynamicDataPath = "/dynamic"
		o.Files.WatchInterval = 10 * time.Minute

		o.Message.Startup = "Bot started"
		o.Message.Spam = "Spam detected for %s"
		o.Message.Dry = "Spam detected for %s (dry)"
		o.Message.Warn = "Warning for %s"
		o.Message.Unban = "Sorry!"
		o.Message.UsernameLabel = "Subscriber"

		o.Server.Enabled = true
		o.Server.ListenAddr = ":9090"
		o.Server.AuthPasswd = "secret"
		o.Server.AuthHash = "$2a$10$test"

		return o
	}

	tests := []struct {
		name     string
		opts     options
		validate func(t *testing.T, settings *config.Settings)
	}{
		{
			name: "all options converted",
			opts: makeFullOpts(),
			validate: func(t *testing.T, settings *config.Settings) {
				// verify all fields are correctly mapped
				assert.Equal(t, "test-instance", settings.InstanceID)
				assert.Equal(t, 100, settings.MinMsgLen)
				assert.Equal(t, 4, settings.MaxShortMsgCount)
				assert.Equal(t, 5, settings.MaxEmoji)
				assert.InEpsilon(t, 0.8, settings.MinSpamProbability, 0.0001)
				assert.InEpsilon(t, 0.9, settings.SimilarityThreshold, 0.0001)
				assert.Equal(t, 3, settings.MultiLangWords)
				assert.Equal(t, "chinese,cyrillic", settings.ProhibitedLangs)
				assert.Equal(t, 2, settings.ProhibitedLangsMin)
				assert.True(t, settings.NoSpamReply)
				assert.True(t, settings.SuppressJoinMessage)
				assert.True(t, settings.ParanoidMode)
				assert.Equal(t, 10, settings.FirstMessagesCount)
				assert.True(t, settings.Training)
				assert.True(t, settings.SoftBan)
				assert.Equal(t, "enabled", settings.Convert)
				assert.Equal(t, 5, settings.MaxBackups)
				assert.True(t, settings.Dry)
				assert.True(t, settings.AggressiveCleanup)
				assert.Equal(t, 200, settings.AggressiveCleanupLimit)

				// telegram settings
				assert.Equal(t, "bot-token", settings.Telegram.Token)
				assert.Equal(t, "test-group", settings.Telegram.Group)
				assert.Equal(t, 5*time.Minute, settings.Telegram.IdleDuration)
				assert.Equal(t, 30*time.Second, settings.Telegram.Timeout)

				// admin settings
				assert.Equal(t, "123456", settings.Admin.AdminGroup)
				assert.True(t, settings.Admin.DisableAdminSpamForward)
				assert.True(t, settings.Admin.NoLinks)
				assert.Equal(t, []int64{1, 2, 3}, settings.Admin.TestingIDs)
				assert.Equal(t, []string{"user1", "user2"}, settings.Admin.SuperUsers)

				// history settings
				assert.Equal(t, 24*time.Hour, settings.History.Duration)
				assert.Equal(t, 100, settings.History.MinSize)
				assert.Equal(t, 1000, settings.History.Size)

				// logger settings
				assert.True(t, settings.Logger.Enabled)
				assert.Equal(t, "test.log", settings.Logger.FileName)
				assert.Equal(t, "50M", settings.Logger.MaxSize)
				assert.Equal(t, 5, settings.Logger.MaxBackups)

				// cas settings
				assert.Equal(t, "https://cas.example.com", settings.CAS.API)
				assert.Equal(t, 10*time.Second, settings.CAS.Timeout)
				assert.Equal(t, "test-agent", settings.CAS.UserAgent)
				assert.Equal(t, "test-cas-token", settings.CAS.Token)

				// meta settings
				assert.Equal(t, 2, settings.Meta.LinksLimit)
				assert.Equal(t, 3, settings.Meta.MentionsLimit)
				assert.True(t, settings.Meta.ImageOnly)
				assert.Equal(t, 40, settings.Meta.ImageTextLen)
				assert.True(t, settings.Meta.LinksOnly)
				assert.True(t, settings.Meta.MentionOnly)
				assert.True(t, settings.Meta.VideosOnly)
				assert.True(t, settings.Meta.DocumentsOnly)
				assert.True(t, settings.Meta.Sticker)
				assert.True(t, settings.Meta.AudiosOnly)
				assert.True(t, settings.Meta.Forward)
				assert.True(t, settings.Meta.Keyboard)
				assert.Equal(t, "@#$", settings.Meta.UsernameSymbols)
				assert.True(t, settings.Meta.ContactOnly)
				assert.True(t, settings.Meta.Giveaway)
				assert.True(t, settings.Meta.ExternalReply)

				// openai settings
				assert.Equal(t, "openai-token", settings.OpenAI.Token)
				assert.Equal(t, "https://custom.api.com", settings.OpenAI.APIBase)
				assert.True(t, settings.OpenAI.Veto)
				assert.Equal(t, "custom prompt", settings.OpenAI.Prompt)
				assert.Equal(t, []string{"/path/to/prompts"}, settings.OpenAI.CustomPrompts)
				assert.Equal(t, "gpt-4", settings.OpenAI.Model)
				assert.Equal(t, 2048, settings.OpenAI.MaxTokensResponse)
				assert.Equal(t, 32000, settings.OpenAI.MaxTokensRequest)
				assert.Equal(t, 5000, settings.OpenAI.MaxSymbolsRequest)
				assert.Equal(t, 3, settings.OpenAI.RetryCount)
				assert.Equal(t, 5, settings.OpenAI.HistorySize)
				assert.Equal(t, "high", settings.OpenAI.ReasoningEffort)
				assert.True(t, settings.OpenAI.CheckShortMessages)

				// gemini settings
				assert.Equal(t, "gemini-token", settings.Gemini.Token)
				assert.True(t, settings.Gemini.Veto)
				assert.Equal(t, "gemini prompt", settings.Gemini.Prompt)
				assert.Equal(t, []string{"/path/to/gprompts"}, settings.Gemini.CustomPrompts)
				assert.Equal(t, "gemma-4", settings.Gemini.Model)
				assert.Equal(t, int32(1500), settings.Gemini.MaxTokensResponse)
				assert.Equal(t, 4096, settings.Gemini.MaxSymbolsRequest)
				assert.Equal(t, 2, settings.Gemini.RetryCount)
				assert.Equal(t, 3, settings.Gemini.HistorySize)
				assert.True(t, settings.Gemini.CheckShortMessages)

				// llm settings
				assert.Equal(t, "all", settings.LLM.Consensus)
				assert.Equal(t, 45*time.Second, settings.LLM.RequestTimeout)

				// delete settings
				assert.True(t, settings.Delete.JoinMessages)
				assert.True(t, settings.Delete.LeaveMessages)

				// duplicates settings
				assert.Equal(t, 3, settings.Duplicates.Threshold)
				assert.Equal(t, 2*time.Hour, settings.Duplicates.Window)

				// report settings
				assert.True(t, settings.Report.Enabled)
				assert.Equal(t, 4, settings.Report.Threshold)
				assert.Equal(t, 6, settings.Report.AutoBanThreshold)
				assert.Equal(t, 20, settings.Report.RateLimit)
				assert.Equal(t, 30*time.Minute, settings.Report.RatePeriod)

				// warn settings
				assert.Equal(t, 3, settings.Warn.Threshold)
				assert.Equal(t, 12*time.Hour, settings.Warn.Window)

				// lua plugins settings
				assert.True(t, settings.LuaPlugins.Enabled)
				assert.Equal(t, "/custom/plugins", settings.LuaPlugins.PluginsDir)
				assert.Equal(t, []string{"plugin1", "plugin2"}, settings.LuaPlugins.EnabledPlugins)
				assert.True(t, settings.LuaPlugins.DynamicReload)

				// abnormal space settings
				assert.True(t, settings.AbnormalSpace.Enabled)
				assert.InEpsilon(t, 0.4, settings.AbnormalSpace.SpaceRatioThreshold, 0.0001)
				assert.InEpsilon(t, 0.8, settings.AbnormalSpace.ShortWordRatioThreshold, 0.0001)
				assert.Equal(t, 2, settings.AbnormalSpace.ShortWordLen)
				assert.Equal(t, 10, settings.AbnormalSpace.MinWords)

				// files settings
				assert.Equal(t, "/samples", settings.Files.SamplesDataPath)
				assert.Equal(t, "/dynamic", settings.Files.DynamicDataPath)
				assert.Equal(t, 10*60, settings.Files.WatchInterval) // converted to seconds

				// message settings
				assert.Equal(t, "Bot started", settings.Message.Startup)
				assert.Equal(t, "Spam detected for %s", settings.Message.Spam)
				assert.Equal(t, "Spam detected for %s (dry)", settings.Message.Dry)
				assert.Equal(t, "Warning for %s", settings.Message.Warn)
				assert.Equal(t, "Sorry!", settings.Message.Unban)
				assert.Equal(t, "Subscriber", settings.Message.UsernameLabel)

				// server settings (AuthUser removed in this merge; hardcoded to tg-spam elsewhere)
				assert.True(t, settings.Server.Enabled)
				assert.Equal(t, ":9090", settings.Server.ListenAddr)
				assert.Equal(t, "$2a$10$test", settings.Server.AuthHash)

				// transient settings
				assert.Equal(t, "sqlite://test.db", settings.Transient.DataBaseURL)
				assert.Equal(t, 30*time.Second, settings.Transient.StorageTimeout)
				assert.True(t, settings.Transient.ConfigDB)
				assert.Equal(t, "test-key", settings.Transient.ConfigDBEncryptKey)
				assert.True(t, settings.Transient.Dbg)
				assert.True(t, settings.Transient.TGDbg)
				assert.True(t, settings.Transient.LuaUnrestricted)
				assert.Equal(t, "secret", settings.Transient.WebAuthPasswd)
			},
		},
		{
			name: "default values",
			opts: options{
				InstanceID: "default-instance",
			},
			validate: func(t *testing.T, settings *config.Settings) {
				assert.Equal(t, "default-instance", settings.InstanceID)
				// verify some defaults are applied
				assert.Equal(t, 0, settings.MinMsgLen)
				assert.Equal(t, 0, settings.MaxShortMsgCount)
				assert.Empty(t, settings.ProhibitedLangs)
				assert.Equal(t, 0, settings.ProhibitedLangsMin)
				assert.Equal(t, 0, settings.MaxEmoji)
				assert.False(t, settings.NoSpamReply)
				assert.False(t, settings.ParanoidMode)
				assert.Empty(t, settings.Telegram.Token)
				assert.Empty(t, settings.Gemini.Token)
				assert.False(t, settings.Report.Enabled)
				assert.Equal(t, 0, settings.Warn.Threshold)
				assert.Equal(t, time.Duration(0), settings.Warn.Window)
				assert.Equal(t, 0, settings.Duplicates.Threshold)
				assert.False(t, settings.Delete.JoinMessages)
				assert.False(t, settings.AggressiveCleanup)
				assert.False(t, settings.Meta.ContactOnly)
				assert.False(t, settings.Meta.Giveaway)
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result := optToSettings(tc.opts)
			tc.validate(t, result)
		})
	}

	t.Run("warn struct-tag defaults flow through", func(t *testing.T) {
		var o options
		require.NoError(t, applyStructTagDefaults(reflect.ValueOf(&o).Elem()))
		settings := optToSettings(o)
		assert.Equal(t, 0, settings.Warn.Threshold, "default threshold must be 0 (disabled)")
		assert.Equal(t, 720*time.Hour, settings.Warn.Window, "default window must match struct tag")
	})
}

func TestSaveAndLoadConfig(t *testing.T) {
	// setup test environment
	setupLog(true)

	tmpDir := t.TempDir()
	dbFile := filepath.Join(tmpDir, "config-test.db")

	t.Run("save and load config", func(t *testing.T) {
		// create test settings with some values
		settings := &config.Settings{
			InstanceID:          "test-instance",
			Dry:                 true,
			SoftBan:             true,
			MinMsgLen:           100,
			MaxEmoji:            5,
			ParanoidMode:        true,
			Training:            true,
			MultiLangWords:      3,
			FirstMessagesCount:  1,
			MinSpamProbability:  50,
			SimilarityThreshold: 0.5,
			Telegram: config.TelegramSettings{
				Group:        "test-group",
				Timeout:      5 * time.Second,
				IdleDuration: 10 * time.Second,
				Token:        "test-token", // token directly in domain model
			},
			OpenAI: config.OpenAISettings{
				Token: "", // empty token
			},
			History: config.HistorySettings{
				Size:     200,
				Duration: 24 * time.Hour,
				MinSize:  500,
			},
			Transient: config.TransientSettings{
				DataBaseURL:    dbFile,
				StorageTimeout: 30 * time.Second,
			},
		}

		// test saving config to DB
		ctx := context.Background()
		err := saveConfigToDB(ctx, settings)
		require.NoError(t, err)

		// create a new settings struct to load into
		loadedSettings := &config.Settings{
			InstanceID: "test-instance",
			Transient: config.TransientSettings{
				DataBaseURL: dbFile,
				ConfigDB:    true,
			},
		}

		// test loading config from DB
		err = loadConfigFromDB(ctx, loadedSettings, nil)
		require.NoError(t, err)

		// verify loaded values match original (except sensitive fields that should be cleared)
		assert.Equal(t, settings.InstanceID, loadedSettings.InstanceID)
		assert.Equal(t, settings.Dry, loadedSettings.Dry)
		assert.Equal(t, settings.SoftBan, loadedSettings.SoftBan)
		assert.Equal(t, settings.MinMsgLen, loadedSettings.MinMsgLen)
		assert.Equal(t, settings.MaxEmoji, loadedSettings.MaxEmoji)
		assert.Equal(t, settings.ParanoidMode, loadedSettings.ParanoidMode)
		assert.Equal(t, settings.Training, loadedSettings.Training)
		assert.Equal(t, settings.MultiLangWords, loadedSettings.MultiLangWords)
		assert.Equal(t, settings.History.Duration, loadedSettings.History.Duration)
		assert.Equal(t, settings.History.MinSize, loadedSettings.History.MinSize)
		assert.Equal(t, settings.History.Size, loadedSettings.History.Size)

		// group-related fields
		assert.Equal(t, settings.Telegram.Group, loadedSettings.Telegram.Group)
		assert.Equal(t, settings.Telegram.Timeout, loadedSettings.Telegram.Timeout)
		assert.Equal(t, settings.Telegram.IdleDuration, loadedSettings.Telegram.IdleDuration)

		// verify original transient fields were NOT loaded
		assert.Equal(t, dbFile, loadedSettings.Transient.DataBaseURL)
		assert.True(t, loadedSettings.Transient.ConfigDB)
		assert.Empty(t, loadedSettings.Transient.StorageTimeout)
	})

	t.Run("verify tokens are stored with domain model", func(t *testing.T) {
		// create test settings with token values in domain models
		settings := &config.Settings{
			InstanceID: "test-instance",
			Telegram: config.TelegramSettings{
				Token: "telegram-token",
			},
			OpenAI: config.OpenAISettings{
				Token: "openai-token",
			},
			Transient: config.TransientSettings{
				DataBaseURL: dbFile,
				Dbg:         true, // debug mode enabled for testing
			},
		}

		// test saving config to DB with debug mode
		ctx := context.Background()
		err := saveConfigToDB(ctx, settings)
		require.NoError(t, err)

		// create a new settings struct to load into
		loadedSettings := &config.Settings{
			InstanceID: "test-instance",
			Transient: config.TransientSettings{
				DataBaseURL: dbFile,
				ConfigDB:    true,
			},
		}

		// test loading config from DB
		err = loadConfigFromDB(ctx, loadedSettings, nil)
		require.NoError(t, err)

		// verify domain model tokens are loaded
		assert.Equal(t, "telegram-token", loadedSettings.Telegram.Token)
		assert.Equal(t, "openai-token", loadedSettings.OpenAI.Token)
	})

	t.Run("verify auth hash is generated and stored", func(t *testing.T) {
		// create test settings with auth password but no hash
		settings := &config.Settings{
			InstanceID: "test-instance",
			Server: config.ServerSettings{
				Enabled:  true,
				AuthHash: "", // no hash provided
			},
			Transient: config.TransientSettings{
				DataBaseURL:   dbFile,
				WebAuthPasswd: "test-password", // password should be hashed
			},
		}

		// save to DB
		ctx := context.Background()
		err := saveConfigToDB(ctx, settings)
		require.NoError(t, err)

		// load from DB with a new settings struct
		loadedSettings := &config.Settings{
			InstanceID: "test-instance",
			Transient: config.TransientSettings{
				DataBaseURL: dbFile,
				ConfigDB:    true,
			},
		}

		err = loadConfigFromDB(ctx, loadedSettings, nil)
		require.NoError(t, err)

		// verify hash in original settings was set
		assert.NotEmpty(t, settings.Server.AuthHash, "Auth hash should be generated in original settings")
		assert.True(t, strings.HasPrefix(settings.Server.AuthHash, "$2a$"),
			"Auth hash should be a bcrypt hash starting with $2a$")

		// verify hash loaded from database
		assert.NotEmpty(t, loadedSettings.Server.AuthHash, "Auth hash should be loaded from database")
		assert.True(t, strings.HasPrefix(loadedSettings.Server.AuthHash, "$2a$"),
			"Loaded auth hash should be a bcrypt hash starting with $2a$")
	})

	t.Run("override cli values", func(t *testing.T) {
		// this test simulates what happens in main.go, where we save CLI values, load from DB, then restore CLI values

		// first save a configuration to the database
		dbSettings := &config.Settings{
			InstanceID:     "test-instance",
			Dry:            true,
			MultiLangWords: 5,
			History: config.HistorySettings{
				Duration: 48 * time.Hour,
			},
			Telegram: config.TelegramSettings{
				Group: "db-group",
			},
			Transient: config.TransientSettings{
				DataBaseURL: dbFile,
			},
		}

		ctx := context.Background()
		err := saveConfigToDB(ctx, dbSettings)
		require.NoError(t, err)

		// create settings with CLI values that should be preserved
		cliSettings := &config.Settings{
			InstanceID: "test-instance",
			Dry:        false,
			Transient: config.TransientSettings{
				DataBaseURL:    dbFile,
				ConfigDB:       true,
				Dbg:            true,
				TGDbg:          true,
				StorageTimeout: 30 * time.Second,
				WebAuthPasswd:  "cli-password",
			},
			Telegram: config.TelegramSettings{
				Group: "cli-group",
				Token: "cli-token",
			},
			OpenAI: config.OpenAISettings{
				Token: "openai-cli-token",
			},
			Server: config.ServerSettings{
				AuthHash: "cli-hash",
			},
		}

		// save original credentials and transient values
		originalTransient := cliSettings.Transient
		telegramToken := cliSettings.Telegram.Token
		openAIToken := cliSettings.OpenAI.Token
		authHash := cliSettings.Server.AuthHash

		// test loading configuration from database
		err = loadConfigFromDB(ctx, cliSettings, nil)
		require.NoError(t, err)

		// restore transient values
		cliSettings.Transient = originalTransient

		// restore credentials directly
		cliSettings.Telegram.Token = telegramToken
		cliSettings.OpenAI.Token = openAIToken
		cliSettings.Server.AuthHash = authHash

		// now verify - CLI values should be preserved
		assert.Equal(t, "test-instance", cliSettings.InstanceID)
		assert.True(t, cliSettings.Transient.Dbg)
		assert.True(t, cliSettings.Transient.TGDbg)
		assert.Equal(t, "cli-password", cliSettings.Transient.WebAuthPasswd)
		assert.Equal(t, "cli-hash", cliSettings.Server.AuthHash)
		assert.Equal(t, "cli-token", cliSettings.Telegram.Token)
		assert.Equal(t, "openai-cli-token", cliSettings.OpenAI.Token)
		assert.Equal(t, 30*time.Second, cliSettings.Transient.StorageTimeout)

		// DB values should be loaded for non-transient fields
		assert.True(t, cliSettings.Dry)                             // from DB
		assert.Equal(t, 5, cliSettings.MultiLangWords)              // from DB
		assert.Equal(t, 48*time.Hour, cliSettings.History.Duration) // from DB
		assert.Equal(t, "db-group", cliSettings.Telegram.Group)     // from DB
	})

	t.Run("error handling - database error", func(t *testing.T) {
		// let's use a path that doesn't exist and that the user definitely doesn't have permissions to create
		invalidPath := "/root/protected/file.db"
		// on non-Unix systems, this might not work, so we'll skip the test if we can actually create this file
		if _, err := os.Stat("/root"); err == nil {
			t.Skip("Can access /root directory, this test might not be reliable")
		}

		invalidSettings := &config.Settings{
			InstanceID: "test-instance",
			Transient: config.TransientSettings{
				DataBaseURL: invalidPath,
				ConfigDB:    true,
			},
		}

		ctx := context.Background()
		err := saveConfigToDB(ctx, invalidSettings)
		require.Error(t, err, "expected error when trying to save to invalid database path")

		err = loadConfigFromDB(ctx, invalidSettings, nil)
		assert.Error(t, err, "expected error when trying to load from invalid database path")
	})

	t.Run("error handling - non-existent config", func(t *testing.T) {
		// use a new database file to ensure no config exists
		newDbFile := filepath.Join(tmpDir, "empty-config.db")

		// first create a valid database with no config
		db, err := engine.NewSqlite(newDbFile, "test-instance")
		require.NoError(t, err)
		db.Close()

		emptySettings := &config.Settings{
			InstanceID: "test-instance",
			Transient: config.TransientSettings{
				DataBaseURL: newDbFile,
				ConfigDB:    true,
			},
		}

		ctx := context.Background()
		// try to load from a database with no config
		err = loadConfigFromDB(ctx, emptySettings, nil)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to load") // matches "failed to load settings from database"
	})

	t.Run("encryption with config db encrypt key", func(t *testing.T) {
		// create test settings with encryption key and sensitive data
		encryptKey := "test-encryption-key-32-chars-long"
		settings := &config.Settings{
			InstanceID: "test-instance",
			Telegram: config.TelegramSettings{
				Token: "telegram-secret-token",
			},
			OpenAI: config.OpenAISettings{
				Token: "openai-secret-token",
			},
			Server: config.ServerSettings{
				AuthHash: "$2a$10$secrethash",
			},
			Transient: config.TransientSettings{
				DataBaseURL:        dbFile,
				ConfigDB:           true,
				ConfigDBEncryptKey: encryptKey,
			},
		}

		// save config to DB
		ctx := context.Background()
		err := saveConfigToDB(ctx, settings)
		require.NoError(t, err)

		// load config without encryption key - should fail to decrypt
		loadedSettingsNoKey := &config.Settings{
			InstanceID: "test-instance",
			Transient: config.TransientSettings{
				DataBaseURL:        dbFile,
				ConfigDB:           true,
				ConfigDBEncryptKey: "", // no key
			},
		}

		err = loadConfigFromDB(ctx, loadedSettingsNoKey, nil)
		require.NoError(t, err) // loading succeeds but tokens should be garbled

		// verify tokens are not decrypted properly
		assert.NotEqual(t, "telegram-secret-token", loadedSettingsNoKey.Telegram.Token)
		assert.NotEqual(t, "openai-secret-token", loadedSettingsNoKey.OpenAI.Token)

		// load config with correct encryption key
		loadedSettingsWithKey := &config.Settings{
			InstanceID: "test-instance",
			Transient: config.TransientSettings{
				DataBaseURL:        dbFile,
				ConfigDB:           true,
				ConfigDBEncryptKey: encryptKey,
			},
		}

		err = loadConfigFromDB(ctx, loadedSettingsWithKey, nil)
		require.NoError(t, err)

		// verify tokens are decrypted properly
		assert.Equal(t, "telegram-secret-token", loadedSettingsWithKey.Telegram.Token)
		assert.Equal(t, "openai-secret-token", loadedSettingsWithKey.OpenAI.Token)
		assert.Equal(t, "$2a$10$secrethash", loadedSettingsWithKey.Server.AuthHash)
	})

	t.Run("save and load with CLI overrides", func(t *testing.T) {
		// simulate the flow in main.go where CLI values override database values

		// first, save initial config to database
		dbSettings := &config.Settings{
			InstanceID: "test-instance",
			Telegram: config.TelegramSettings{
				Group: "db-group",
				Token: "db-token",
			},
			Server: config.ServerSettings{
				Enabled:  true,
				AuthHash: "$2a$10$dbhash",
			},
			Transient: config.TransientSettings{
				DataBaseURL:   dbFile,
				WebAuthPasswd: "db-password",
			},
		}

		ctx := context.Background()
		err := saveConfigToDB(ctx, dbSettings)
		require.NoError(t, err)

		// create CLI options with explicit password override; pre-populate
		// struct-tag defaults so the override comparison only fires for the
		// fields the operator actually set
		var cliOpts options
		require.NoError(t, applyStructTagDefaults(reflect.ValueOf(&cliOpts).Elem()))
		cliOpts.InstanceID = "test-instance"
		cliOpts.Server.AuthPasswd = "cli-password"

		defaults, err := defaultSettingsTemplate()
		require.NoError(t, err)

		// load settings from database
		loadedSettings := &config.Settings{
			InstanceID: "test-instance",
			Transient: config.TransientSettings{
				DataBaseURL: dbFile,
				ConfigDB:    true,
			},
		}

		err = loadConfigFromDB(ctx, loadedSettings, nil)
		require.NoError(t, err)

		// apply CLI overrides
		applyCLIOverrides(loadedSettings, cliOpts, defaults)

		// verify database values were loaded
		assert.Equal(t, "db-group", loadedSettings.Telegram.Group)
		assert.Equal(t, "db-token", loadedSettings.Telegram.Token)

		// verify CLI override was applied
		assert.Equal(t, "cli-password", loadedSettings.Transient.WebAuthPasswd)
		assert.Empty(t, loadedSettings.Server.AuthHash) // hash cleared when password provided
	})

	t.Run("round-trip all new master feature groups", func(t *testing.T) {
		// use a fresh DB file and encryption key so Gemini.Token round-trips via ENC: prefix
		freshDBFile := filepath.Join(tmpDir, "all-groups.db")
		encryptKey := "test-encryption-key-32-chars-long"

		settings := &config.Settings{
			InstanceID: "test-instance",
			Delete: config.DeleteSettings{
				JoinMessages:  true,
				LeaveMessages: true,
			},
			Meta: config.MetaSettings{
				ContactOnly: true,
				Giveaway:    true,
			},
			Gemini: config.GeminiSettings{
				Token:              "gemini-secret-token",
				Veto:               true,
				Prompt:             "gemini prompt",
				CustomPrompts:      []string{"cp1", "cp2"},
				Model:              "gemini-2.5-flash",
				MaxTokensResponse:  1024,
				MaxSymbolsRequest:  9000,
				RetryCount:         2,
				HistorySize:        5,
				CheckShortMessages: true,
			},
			LLM: config.LLMSettings{
				Consensus:      "all",
				RequestTimeout: 45 * time.Second,
			},
			Duplicates: config.DuplicatesSettings{
				Threshold: 3,
				Window:    2 * time.Minute,
			},
			Report: config.ReportSettings{
				Enabled:          true,
				Threshold:        5,
				AutoBanThreshold: 10,
				RateLimit:        7,
				RatePeriod:       15 * time.Minute,
			},
			AggressiveCleanup:      true,
			AggressiveCleanupLimit: 50,
			Transient: config.TransientSettings{
				DataBaseURL:        freshDBFile,
				ConfigDBEncryptKey: encryptKey,
			},
		}

		ctx := context.Background()
		err := saveConfigToDB(ctx, settings)
		require.NoError(t, err)

		loaded := &config.Settings{
			InstanceID: "test-instance",
			Transient: config.TransientSettings{
				DataBaseURL:        freshDBFile,
				ConfigDB:           true,
				ConfigDBEncryptKey: encryptKey,
			},
		}
		err = loadConfigFromDB(ctx, loaded, nil)
		require.NoError(t, err)

		assert.Equal(t, settings.Delete, loaded.Delete, "Delete group round-trip")
		assert.Equal(t, settings.Meta.ContactOnly, loaded.Meta.ContactOnly)
		assert.Equal(t, settings.Meta.Giveaway, loaded.Meta.Giveaway)
		assert.Equal(t, settings.Gemini, loaded.Gemini, "Gemini group round-trip incl. encrypted token")
		assert.Equal(t, settings.LLM, loaded.LLM, "LLM group round-trip")
		assert.Equal(t, settings.Duplicates, loaded.Duplicates, "Duplicates group round-trip")
		assert.Equal(t, settings.Report, loaded.Report, "Report group round-trip")
		assert.Equal(t, settings.AggressiveCleanup, loaded.AggressiveCleanup)
		assert.Equal(t, settings.AggressiveCleanupLimit, loaded.AggressiveCleanupLimit)
	})
}

func TestSaveConfigToDB_StoresCLICredentials(t *testing.T) {
	setupLog(true)
	dbFile := filepath.Join(t.TempDir(), "cli-credentials.db")
	ctx := context.Background()

	// save-config after --confdb loading carries CredentialsFromCLI; the explicit
	// command must still write the command-line credential to the database
	settings := &config.Settings{
		InstanceID: "test-instance",
		Jev:        config.JevSettings{Token: "cli-jev-token"},
		Transient: config.TransientSettings{
			DataBaseURL:        dbFile,
			CredentialsFromCLI: []string{config.FieldJevToken},
		},
	}
	require.NoError(t, saveConfigToDB(ctx, settings))
	assert.Equal(t, []string{config.FieldJevToken}, settings.Transient.CredentialsFromCLI, "caller's settings are untouched")

	loaded := &config.Settings{
		InstanceID: "test-instance",
		Transient:  config.TransientSettings{DataBaseURL: dbFile, ConfigDB: true},
	}
	require.NoError(t, loadConfigFromDB(ctx, loaded, nil))
	assert.Equal(t, "cli-jev-token", loaded.Jev.Token)
}

func TestLoadConfigFromDB_AppliesDefaults(t *testing.T) {
	setupLog(true)
	tmpDir := t.TempDir()
	dbFile := filepath.Join(tmpDir, "partial-blob.db")

	partial := &config.Settings{
		InstanceID: "test-instance",
		Transient: config.TransientSettings{
			DataBaseURL: dbFile,
		},
	}
	ctx := context.Background()
	require.NoError(t, saveConfigToDB(ctx, partial))

	loaded := &config.Settings{
		InstanceID: "test-instance",
		Transient: config.TransientSettings{
			DataBaseURL: dbFile,
			ConfigDB:    true,
		},
	}

	defaults, err := defaultSettingsTemplate()
	require.NoError(t, err)

	require.NoError(t, loadConfigFromDB(ctx, loaded, defaults))

	// fields without zero-aware semantics are filled from the CLI-default template
	assert.Equal(t, ":8080", loaded.Server.ListenAddr, "Server.ListenAddr filled from template")
	assert.Equal(t, 30*time.Second, loaded.LLM.RequestTimeout, "LLM.RequestTimeout filled from template")
	assert.Equal(t, 16000, loaded.OpenAI.MaxSymbolsRequest, "OpenAI.MaxSymbolsRequest filled from template")
	assert.Equal(t, "data", loaded.Files.DynamicDataPath, "Files.DynamicDataPath filled from template")
	assert.Equal(t, "any", loaded.LLM.Consensus, "LLM.Consensus filled from template")
	assert.Equal(t, 24*time.Hour, loaded.History.Duration, "History.Duration filled from template")

	// zero-aware paths stay at the operator's persisted zero even though template has non-zero
	assert.Equal(t, 0, loaded.Meta.LinksLimit, "Meta.LinksLimit stays 0 (zero-aware, template=-1)")
	assert.Equal(t, 0, loaded.Meta.MentionsLimit, "Meta.MentionsLimit stays 0 (zero-aware, template=-1)")
	assert.Equal(t, 0, loaded.MaxEmoji, "MaxEmoji stays 0 (zero-aware, template=2)")
	assert.Equal(t, 0, loaded.Report.RateLimit, "Report.RateLimit stays 0 (zero-aware, template=10)")
	assert.Equal(t, 0, loaded.MaxBackups, "MaxBackups stays 0 (zero-aware, template=10)")
	assert.Equal(t, 0, loaded.FirstMessagesCount, "FirstMessagesCount stays 0 (zero-aware, template=1)")
	assert.Equal(t, 0, loaded.MinMsgLen, "MinMsgLen stays 0 (zero-aware, template=50)")

	// instanceID round-trips from DB (non-zero), not filled from template
	assert.Equal(t, "test-instance", loaded.InstanceID)

	// transient values untouched by ApplyDefaults
	assert.Equal(t, dbFile, loaded.Transient.DataBaseURL)
	assert.True(t, loaded.Transient.ConfigDB)
}

func TestLoadConfigFromDB_PreservesCLIInstanceIDOnEmptyBlob(t *testing.T) {
	setupLog(true)
	tmpDir := t.TempDir()
	dbFile := filepath.Join(tmpDir, "empty-instance.db")

	// persist a blob with InstanceID="" — mirrors what an external wrapper
	// writes when it builds the JSON without setting instance_id. saveConfigToDB
	// here uses the empty InstanceID for the engine gid too, which is fine for
	// the test fixture; the bug under test is what loadConfigFromDB does next.
	blob := &config.Settings{
		InstanceID: "",
		Dry:        true,
		Telegram:   config.TelegramSettings{Group: "g"},
		Transient:  config.TransientSettings{DataBaseURL: dbFile},
	}
	ctx := context.Background()
	require.NoError(t, saveConfigToDB(ctx, blob))

	// rebind the DB file path so the subsequent loadConfigFromDB opens it under
	// the CLI-supplied InstanceID. Without the preserve-on-empty branch, after
	// *settings = *dbSettings the value would become "" and every later
	// makeDB call in activateServer would bind to gid="", breaking
	// POST /config/reload with "no settings found in database".
	loaded := &config.Settings{
		InstanceID: "cli-instance",
		Transient: config.TransientSettings{
			DataBaseURL: dbFile,
			ConfigDB:    true,
		},
	}
	// the blob row sits under gid="" (saveConfigToDB used the empty InstanceID),
	// so manually re-key it to gid="cli-instance" to match the load path. This
	// stages the exact disk layout the bug produces in production: a row whose
	// gid matches the CLI value but whose JSON blob has instance_id="".
	rekeyConfigBlobGID(t, dbFile, "cli-instance")

	require.NoError(t, loadConfigFromDB(ctx, loaded, nil))
	assert.Equal(t, "cli-instance", loaded.InstanceID, "CLI value must be retained when blob is empty")
	assert.True(t, loaded.Dry, "other fields still come from the blob")
}

// rekeyConfigBlobGID rewrites the gid column of every row in the config table
// of the given sqlite file. Used to stage a row whose gid matches the CLI
// value but whose JSON blob has instance_id="" (the exact disk layout
// produced by external wrappers that build the config JSON themselves).
func rekeyConfigBlobGID(t *testing.T, dbFile, newGID string) {
	t.Helper()
	db, err := engine.New(context.Background(), dbFile, "")
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	_, err = db.Exec("UPDATE config SET gid = $1", newGID)
	require.NoError(t, err)
}

func TestLoadConfigFromDB_DoesNotOverrideExisting(t *testing.T) {
	setupLog(true)
	tmpDir := t.TempDir()
	dbFile := filepath.Join(tmpDir, "complete-blob.db")

	// persist a complete settings blob with explicit operator values for the
	// same fields that TestLoadConfigFromDB_AppliesDefaults checks. ApplyDefaults
	// must leave these alone because the target is non-zero.
	complete := &config.Settings{
		InstanceID: "test-instance",
		MinMsgLen:  321,
		Telegram: config.TelegramSettings{
			Timeout: 45 * time.Second,
		},
		Server: config.ServerSettings{
			ListenAddr: ":9090",
		},
		Files: config.FilesSettings{
			DynamicDataPath: "/custom/data",
		},
		LLM: config.LLMSettings{
			Consensus:      "all",
			RequestTimeout: 99 * time.Second,
		},
		OpenAI: config.OpenAISettings{
			MaxSymbolsRequest: 4242,
		},
		History: config.HistorySettings{
			Duration: 48 * time.Hour,
		},
		Transient: config.TransientSettings{
			DataBaseURL: dbFile,
		},
	}
	ctx := context.Background()
	require.NoError(t, saveConfigToDB(ctx, complete))

	loaded := &config.Settings{
		InstanceID: "test-instance",
		Transient: config.TransientSettings{
			DataBaseURL: dbFile,
			ConfigDB:    true,
		},
	}

	defaults, err := defaultSettingsTemplate()
	require.NoError(t, err)

	require.NoError(t, loadConfigFromDB(ctx, loaded, defaults))

	assert.Equal(t, ":9090", loaded.Server.ListenAddr, "DB value preserved, not replaced by template :8080")
	assert.Equal(t, 321, loaded.MinMsgLen, "DB value preserved, not replaced by template 50")
	assert.Equal(t, 45*time.Second, loaded.Telegram.Timeout)
	assert.Equal(t, "/custom/data", loaded.Files.DynamicDataPath, "DB value preserved, not replaced by template 'data'")
	assert.Equal(t, "all", loaded.LLM.Consensus, "DB value preserved, not replaced by template 'any'")
	assert.Equal(t, 99*time.Second, loaded.LLM.RequestTimeout, "DB value preserved, not replaced by template 30s")
	assert.Equal(t, 4242, loaded.OpenAI.MaxSymbolsRequest, "DB value preserved, not replaced by template 16000")
	assert.Equal(t, 48*time.Hour, loaded.History.Duration, "DB value preserved, not replaced by template 24h")
}

func TestLoadConfigFromDB_OmittedZeroAwareKeysGetDefaults(t *testing.T) {
	setupLog(true)
	type want struct {
		links, mentions, emoji, first, rate, backups, minLen int
		minProb, similarity                                  float64
		casAPI                                               string
	}
	tests := []struct {
		name string
		blob string
		want want
	}{
		{name: "omitted keys take defaults", blob: `{"telegram":{"token":"123:abc","group":"-100123"},"dry":false}`,
			want: want{links: -1, mentions: -1, emoji: 2, first: 1, rate: 10, backups: 10, minLen: 50, minProb: 50, similarity: 0.5,
				casAPI: "https://api.cas.chat"}},
		{name: "cas group without api takes the default", blob: `{"cas":{"token":"cas-token"}}`,
			want: want{links: -1, mentions: -1, emoji: 2, first: 1, rate: 10, backups: 10, minLen: 50, minProb: 50, similarity: 0.5,
				casAPI: "https://api.cas.chat"}},
		{name: "explicit zeros survive", blob: `{"meta":{"links_limit":0},"max_emoji":0,"report":{"rate_limit":0},"min_msg_len":0,` +
			`"cas":{"api":""}}`,
			want: want{links: 0, mentions: -1, emoji: 0, first: 1, rate: 0, backups: 10, minLen: 0, minProb: 50, similarity: 0.5}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			dbFile := filepath.Join(t.TempDir(), "external-blob.db")
			writeRawConfigBlob(t, dbFile, "test-instance", tt.blob)

			defaults, err := defaultSettingsTemplate()
			require.NoError(t, err)
			loaded := &config.Settings{
				InstanceID: "test-instance",
				Transient:  config.TransientSettings{DataBaseURL: dbFile, ConfigDB: true},
			}
			require.NoError(t, loadConfigFromDB(ctx, loaded, defaults))

			got := want{links: loaded.Meta.LinksLimit, mentions: loaded.Meta.MentionsLimit, emoji: loaded.MaxEmoji,
				first: loaded.FirstMessagesCount, rate: loaded.Report.RateLimit, backups: loaded.MaxBackups, minLen: loaded.MinMsgLen,
				minProb: loaded.MinSpamProbability, similarity: loaded.SimilarityThreshold, casAPI: loaded.CAS.API}
			assert.Equal(t, tt.want, got)
			assert.Equal(t, "test-instance", loaded.InstanceID, "template instance id must not replace the CLI value")
			assert.True(t, loaded.Transient.ConfigDB)
		})
	}
}

func TestMakeSettingsStore(t *testing.T) {
	const key = "test-master-key-at-least-20-chars"
	tests := []struct {
		name, encryptKey string
	}{
		{name: "plain", encryptKey: ""},
		{name: "encrypted", encryptKey: key},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			token := "123:abc"
			if tt.encryptKey != "" {
				crypter, err := config.NewCrypter(tt.encryptKey, "test-instance")
				require.NoError(t, err)
				token, err = crypter.Encrypt(token)
				require.NoError(t, err)
			}
			dbFile := filepath.Join(t.TempDir(), "store.db")
			writeRawConfigBlob(t, dbFile, "test-instance", `{"telegram":{"token":"`+token+`"},"meta":{"mentions_limit":0}}`)

			db, err := engine.New(ctx, dbFile, "test-instance")
			require.NoError(t, err)
			defer func() { _ = db.Close() }()
			settings := &config.Settings{InstanceID: "test-instance",
				Transient: config.TransientSettings{ConfigDBEncryptKey: tt.encryptKey}}
			store, err := makeSettingsStore(ctx, db, settings)
			require.NoError(t, err)

			loaded, err := store.Load(ctx)
			require.NoError(t, err)
			assert.Equal(t, -1, loaded.Meta.LinksLimit, "omitted zero-aware key takes its default")
			assert.Equal(t, 0, loaded.Meta.MentionsLimit, "stored zero kept")
			assert.Equal(t, "123:abc", loaded.Telegram.Token)
			assert.Empty(t, loaded.InstanceID)
		})
	}

	t.Run("bad encryption key", func(t *testing.T) {
		db, err := engine.New(context.Background(), filepath.Join(t.TempDir(), "store.db"), "test-instance")
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		settings := &config.Settings{Transient: config.TransientSettings{ConfigDBEncryptKey: "short"}}
		_, err = makeSettingsStore(context.Background(), db, settings)
		require.ErrorContains(t, err, "invalid encryption key for settings store")
	})
}

func writeRawConfigBlob(t *testing.T, dbFile, gid, data string) {
	t.Helper()
	ctx := context.Background()
	db, err := engine.New(ctx, dbFile, gid)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	_, err = config.NewStore(ctx, db)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, "INSERT INTO config (gid, data) VALUES (?, ?)", gid, data)
	require.NoError(t, err)
}

func TestDefaultSettingsTemplate_KeyFields(t *testing.T) {
	tmpl, err := defaultSettingsTemplate()
	require.NoError(t, err)
	require.NotNil(t, tmpl)

	// strings sourced from CLI struct tags
	assert.Equal(t, "tg-spam", tmpl.InstanceID, "InstanceID default")
	assert.Equal(t, ":8080", tmpl.Server.ListenAddr, "Server.ListenAddr default")
	assert.Equal(t, "data", tmpl.Files.DynamicDataPath, "Files.DynamicDataPath default")
	assert.Equal(t, "https://api.cas.chat", tmpl.CAS.API, "CAS.API default")
	assert.Equal(t, "any", tmpl.LLM.Consensus, "LLM.Consensus default")
	assert.Equal(t, "gpt-4o-mini", tmpl.OpenAI.Model, "OpenAI.Model default")
	assert.Equal(t, "gemma-4-31b-it", tmpl.Gemini.Model, "Gemini.Model default")
	assert.Equal(t, "this is spam", tmpl.Message.Spam, "Message.Spam default")
	assert.Equal(t, "tg-spam.log", tmpl.Logger.FileName, "Logger.FileName default")
	assert.Equal(t, "100M", tmpl.Logger.MaxSize, "Logger.MaxSize default")
	assert.Equal(t, "enabled", tmpl.Convert, "Convert default")

	// durations
	assert.Equal(t, 30*time.Second, tmpl.LLM.RequestTimeout, "LLM.RequestTimeout default")
	assert.Equal(t, 30*time.Second, tmpl.Telegram.Timeout, "Telegram.Timeout default")
	assert.Equal(t, 30*time.Second, tmpl.Telegram.IdleDuration, "Telegram.IdleDuration default")
	assert.Equal(t, 24*time.Hour, tmpl.History.Duration, "HistoryDuration default")
	assert.Equal(t, 5*time.Second, tmpl.CAS.Timeout, "CAS.Timeout default")
	assert.Equal(t, time.Hour, tmpl.Duplicates.Window, "Duplicates.Window default")
	assert.Equal(t, time.Hour, tmpl.Reactions.Window, "Reactions.Window default")
	assert.Equal(t, time.Hour, tmpl.Report.RatePeriod, "Report.RatePeriod default")

	// ints (including negatives that should round-trip via the int dispatcher)
	assert.Equal(t, 1000, tmpl.History.MinSize, "HistoryMinSize default")
	assert.Equal(t, 100, tmpl.History.Size, "HistorySize default")
	assert.Equal(t, 16000, tmpl.OpenAI.MaxSymbolsRequest, "OpenAI.MaxSymbolsRequest default")
	assert.Equal(t, 1024, tmpl.OpenAI.MaxTokensResponse, "OpenAI.MaxTokensResponse default")
	assert.Equal(t, int32(1024), tmpl.Gemini.MaxTokensResponse, "Gemini.MaxTokensResponse default (int32)")
	assert.Equal(t, -1, tmpl.Meta.LinksLimit, "Meta.LinksLimit default")
	assert.Equal(t, -1, tmpl.Meta.MentionsLimit, "Meta.MentionsLimit default")
	assert.Equal(t, 2, tmpl.MaxEmoji, "MaxEmoji default")
	assert.Equal(t, 50, tmpl.MinMsgLen, "MinMsgLen default")
	assert.Equal(t, 1, tmpl.FirstMessagesCount, "FirstMessagesCount default")
	assert.Equal(t, 10, tmpl.Report.RateLimit, "Report.RateLimit default")
	assert.Equal(t, 10, tmpl.MaxBackups, "MaxBackups default")

	// floats
	assert.InEpsilon(t, 0.5, tmpl.SimilarityThreshold, 0.0001, "SimilarityThreshold default")
	assert.InEpsilon(t, 50.0, tmpl.MinSpamProbability, 0.0001, "MinSpamProbability default")
	assert.InEpsilon(t, 0.3, tmpl.AbnormalSpace.SpaceRatioThreshold, 0.0001, "AbnormalSpace.SpaceRatioThreshold default")
	assert.InEpsilon(t, 0.7, tmpl.AbnormalSpace.ShortWordRatioThreshold, 0.0001, "AbnormalSpace.ShortWordRatioThreshold default")

	// bools default to false (no default tag)
	assert.False(t, tmpl.Server.Enabled, "Server.Enabled default false")
	assert.False(t, tmpl.Dry, "Dry default false")
	assert.False(t, tmpl.Training, "Training default false")
}

func TestDefaultSettingsTemplate_EnvVarsDoNotPolluteTemplate(t *testing.T) {
	// load-bearing test: prove we avoided the go-flags env-pollution trap.
	// go-flags reads os.LookupEnv(envKey) BEFORE the default tag during
	// parser init (option.go:328-352, clearDefault), so building the template
	// via Parse([]string{}) would let SERVER_LISTEN, FILES_DYNAMIC, etc.
	// silently override struct-tag defaults whenever those env vars are set.
	t.Setenv("SERVER_LISTEN", ":9999")
	t.Setenv("FILES_DYNAMIC", "/custom/dynamic/path")
	t.Setenv("REPORT_RATE_LIMIT", "99")
	t.Setenv("INSTANCE_ID", "polluted-instance")
	t.Setenv("LLM_REQUEST_TIMEOUT", "5m")
	t.Setenv("CAS_API", "https://evil.example.com")

	tmpl, err := defaultSettingsTemplate()
	require.NoError(t, err)

	assert.Equal(t, ":8080", tmpl.Server.ListenAddr, "Server.ListenAddr must come from struct tag, not env")
	assert.Equal(t, "data", tmpl.Files.DynamicDataPath, "Files.DynamicDataPath must come from struct tag, not env")
	assert.Equal(t, 10, tmpl.Report.RateLimit, "Report.RateLimit must come from struct tag, not env")
	assert.Equal(t, "tg-spam", tmpl.InstanceID, "InstanceID must come from struct tag, not env")
	assert.Equal(t, 30*time.Second, tmpl.LLM.RequestTimeout, "LLM.RequestTimeout must come from struct tag, not env")
	assert.Equal(t, "https://api.cas.chat", tmpl.CAS.API, "CAS.API must come from struct tag, not env")
}

func TestDefaultSettingsTemplate_TypeDispatch(t *testing.T) {
	t.Run("string", func(t *testing.T) {
		var s string
		require.NoError(t, setFieldFromDefaultTag(reflect.ValueOf(&s).Elem(), "hello"))
		assert.Equal(t, "hello", s)
	})

	t.Run("string empty default", func(t *testing.T) {
		s := "preset"
		require.NoError(t, setFieldFromDefaultTag(reflect.ValueOf(&s).Elem(), ""))
		assert.Empty(t, s, "empty default tag must clear the field")
	})

	t.Run("bool true", func(t *testing.T) {
		var b bool
		require.NoError(t, setFieldFromDefaultTag(reflect.ValueOf(&b).Elem(), "true"))
		assert.True(t, b)
	})

	t.Run("bool false", func(t *testing.T) {
		b := true
		require.NoError(t, setFieldFromDefaultTag(reflect.ValueOf(&b).Elem(), "false"))
		assert.False(t, b)
	})

	t.Run("int positive", func(t *testing.T) {
		var i int
		require.NoError(t, setFieldFromDefaultTag(reflect.ValueOf(&i).Elem(), "42"))
		assert.Equal(t, 42, i)
	})

	t.Run("int negative", func(t *testing.T) {
		var i int
		require.NoError(t, setFieldFromDefaultTag(reflect.ValueOf(&i).Elem(), "-1"))
		assert.Equal(t, -1, i)
	})

	t.Run("int32", func(t *testing.T) {
		var i int32
		require.NoError(t, setFieldFromDefaultTag(reflect.ValueOf(&i).Elem(), "1024"))
		assert.Equal(t, int32(1024), i)
	})

	t.Run("int64", func(t *testing.T) {
		var i int64
		require.NoError(t, setFieldFromDefaultTag(reflect.ValueOf(&i).Elem(), "9876543210"))
		assert.Equal(t, int64(9876543210), i)
	})

	t.Run("float64", func(t *testing.T) {
		var f float64
		require.NoError(t, setFieldFromDefaultTag(reflect.ValueOf(&f).Elem(), "0.7"))
		assert.InEpsilon(t, 0.7, f, 0.0001)
	})

	t.Run("duration zero", func(t *testing.T) {
		var d time.Duration
		require.NoError(t, setFieldFromDefaultTag(reflect.ValueOf(&d).Elem(), "0s"))
		assert.Equal(t, time.Duration(0), d)
	})

	t.Run("duration human-readable", func(t *testing.T) {
		var d time.Duration
		require.NoError(t, setFieldFromDefaultTag(reflect.ValueOf(&d).Elem(), "24h"))
		assert.Equal(t, 24*time.Hour, d)
	})

	t.Run("invalid bool returns error", func(t *testing.T) {
		var b bool
		err := setFieldFromDefaultTag(reflect.ValueOf(&b).Elem(), "notabool")
		require.Error(t, err)
	})

	t.Run("invalid int returns error", func(t *testing.T) {
		var i int
		err := setFieldFromDefaultTag(reflect.ValueOf(&i).Elem(), "notanint")
		require.Error(t, err)
	})

	t.Run("invalid duration returns error", func(t *testing.T) {
		var d time.Duration
		err := setFieldFromDefaultTag(reflect.ValueOf(&d).Elem(), "notaduration")
		require.Error(t, err)
	})

	t.Run("unsupported kind returns error", func(t *testing.T) {
		// slices have no default tags in the options struct, but the dispatcher
		// must still surface them so a future contributor adding one is caught
		var s []string
		err := setFieldFromDefaultTag(reflect.ValueOf(&s).Elem(), "x,y,z")
		require.Error(t, err)
	})
}

func TestDefaultSettingsTemplate_FieldsWithoutTag(t *testing.T) {
	tmpl, err := defaultSettingsTemplate()
	require.NoError(t, err)

	// fields without `default:` tags must keep their Go zero value
	assert.Empty(t, tmpl.Telegram.Token, "Telegram.Token has no default tag")
	assert.Empty(t, tmpl.Telegram.Group, "Telegram.Group has no default tag")
	assert.Empty(t, tmpl.OpenAI.Token, "OpenAI.Token has no default tag")
	assert.Empty(t, tmpl.Gemini.Token, "Gemini.Token has no default tag")
	assert.Empty(t, tmpl.Server.AuthHash, "Server.AuthHash empty default")
	assert.Empty(t, tmpl.Files.SamplesDataPath, "Files.SamplesDataPath has no default tag")
	assert.Empty(t, tmpl.Admin.AdminGroup, "AdminGroup has no default tag")
	assert.Empty(t, tmpl.Meta.UsernameSymbols, "Meta.UsernameSymbols has no default tag")

	// slice fields with no default tag stay nil
	assert.Nil(t, tmpl.Admin.SuperUsers, "SuperUsers slice has no default tag")
	assert.Nil(t, tmpl.Admin.TestingIDs, "TestingIDs slice has no default tag")
	assert.Nil(t, tmpl.OpenAI.CustomPrompts, "OpenAI.CustomPrompts slice has no default tag")
	assert.Nil(t, tmpl.Gemini.CustomPrompts, "Gemini.CustomPrompts slice has no default tag")
	assert.Nil(t, tmpl.LuaPlugins.EnabledPlugins, "LuaPlugins.EnabledPlugins slice has no default tag")
}

// legacy-mode WebAuthPasswd flow verified by reading optToSettings:
// app/main.go:1486 sets `WebAuthPasswd: opts.Server.AuthPasswd` (CLI default
// "auto"), so legacy mode never reaches the empty/empty case — the auto-auth
// fallback only triggers when --confdb loads settings without an AuthHash AND
// the operator did not pass --server.auth on the CLI.
func Test_applyAutoAuthFallback_EmptyAuthGeneratesPassword(t *testing.T) {
	settings := &config.Settings{}
	settings.Server.Enabled = true
	settings.Server.AuthHash = ""
	settings.Transient.WebAuthPasswd = ""
	settings.Transient.AuthFromCLI = false

	applyAutoAuthFallback(settings)

	assert.Equal(t, "auto", settings.Transient.WebAuthPasswd, "fallback should set WebAuthPasswd=auto")
	assert.Empty(t, settings.Server.AuthHash, "AuthHash is generated later by activateServer, not by the fallback")
	assert.True(t, settings.Transient.AuthFromCLI,
		"AuthFromCLI must be set so loadConfigHandler preserves the generated AuthHash across /config/reload")
}

// load-bearing regression for the explicit no-auth opt-out path: when an
// operator deliberately passes --server.auth= (empty) on the CLI,
// applyCLIOverrides sets AuthFromCLI=true. The auto-auth fallback must
// honor that opt-out and leave WebAuthPasswd empty.
func Test_applyAutoAuthFallback_ExplicitCLIEmpty_DoesNotAutoAuth(t *testing.T) {
	settings := &config.Settings{}
	settings.Server.Enabled = true
	settings.Server.AuthHash = ""
	settings.Transient.WebAuthPasswd = ""
	settings.Transient.AuthFromCLI = true

	applyAutoAuthFallback(settings)

	assert.Empty(t, settings.Transient.WebAuthPasswd, "AuthFromCLI=true must opt out of auto-auth")
	assert.Empty(t, settings.Server.AuthHash)
}

func Test_applyAutoAuthFallback_NonEmptyAuthHashUnchanged(t *testing.T) {
	settings := &config.Settings{}
	settings.Server.Enabled = true
	settings.Server.AuthHash = "$2a$10$existing-bcrypt-hash"
	settings.Transient.WebAuthPasswd = ""
	settings.Transient.AuthFromCLI = false

	applyAutoAuthFallback(settings)

	assert.Empty(t, settings.Transient.WebAuthPasswd, "non-empty AuthHash short-circuits the fallback")
	assert.Equal(t, "$2a$10$existing-bcrypt-hash", settings.Server.AuthHash, "existing AuthHash preserved")
}

func Test_applyAutoAuthFallback_DisabledServerSkipsAutoAuth(t *testing.T) {
	settings := &config.Settings{}
	settings.Server.Enabled = false
	settings.Server.AuthHash = ""
	settings.Transient.WebAuthPasswd = ""
	settings.Transient.AuthFromCLI = false

	applyAutoAuthFallback(settings)

	assert.Empty(t, settings.Transient.WebAuthPasswd, "disabled server must skip the fallback")
	assert.Empty(t, settings.Server.AuthHash)
}

func Test_applyAutoAuthFallback_NonEmptyPasswdHonored(t *testing.T) {
	settings := &config.Settings{}
	settings.Server.Enabled = true
	settings.Server.AuthHash = ""
	settings.Transient.WebAuthPasswd = "custom"
	settings.Transient.AuthFromCLI = false

	applyAutoAuthFallback(settings)

	assert.Equal(t, "custom", settings.Transient.WebAuthPasswd, "existing custom password must not be overwritten by 'auto'")
	assert.Empty(t, settings.Server.AuthHash)
}

func TestOptToSettings_Jev(t *testing.T) {
	var opts options
	opts.Jev.Token = "jev-token"
	opts.Jev.APIBase = "https://proxy.example/v1"
	opts.Jev.Veto = true
	opts.Jev.Model = "jev-1.13.0"
	opts.Jev.Question = "Is `message` spam?"
	opts.Jev.CriteriaSpam = "promotes"
	opts.Jev.CriteriaHam = "conversation"
	opts.Jev.Threshold = 0.42
	opts.Jev.MaxSymbolsRequest = 1234
	opts.Jev.RetryCount = 3
	opts.Jev.HistorySize = 7
	opts.Jev.CheckShortMessages = true
	opts.Jev.GibberishThreshold = 0.55

	got := optToSettings(opts)
	assert.Equal(t, "jev-token", got.Jev.Token)
	assert.Equal(t, "https://proxy.example/v1", got.Jev.APIBase)
	assert.True(t, got.Jev.Veto)
	assert.Equal(t, "jev-1.13.0", got.Jev.Model)
	assert.Equal(t, "Is `message` spam?", got.Jev.Question)
	assert.Equal(t, "promotes", got.Jev.CriteriaSpam)
	assert.Equal(t, "conversation", got.Jev.CriteriaHam)
	assert.InDelta(t, 0.42, got.Jev.Threshold, 0.0001)
	assert.Equal(t, 1234, got.Jev.MaxSymbolsRequest)
	assert.Equal(t, 3, got.Jev.RetryCount)
	assert.Equal(t, 7, got.Jev.HistorySize)
	assert.True(t, got.Jev.CheckShortMessages)
	assert.InDelta(t, 0.55, got.Jev.GibberishThreshold, 0.0001)
}

// the question and criteria defaults must arrive from the struct tags, because
// defaultSettingsTemplate fills by reflection over them before Validate runs
func TestJevTokenOnlyStartupPassesValidate(t *testing.T) {
	template, err := defaultSettingsTemplate()
	require.NoError(t, err)

	require.NotEmpty(t, template.Jev.Question, "question default must come from the struct tag")
	require.NotEmpty(t, template.Jev.CriteriaSpam)
	require.NotEmpty(t, template.Jev.CriteriaHam)
	assert.InDelta(t, 0.30, template.Jev.Threshold, 0.0001)
	assert.Zero(t, template.Jev.GibberishThreshold, "the gibberish check is opt-in")
	assert.Equal(t, 6000, template.Jev.MaxSymbolsRequest)
	assert.Equal(t, "jev-1.13.0", template.Jev.Model)
	assert.Empty(t, template.Jev.APIBase, "apibase must carry no default, or token-only gating breaks")

	template.Jev.Token = "only-a-token"
	require.NoError(t, template.Validate())
}

func TestJevFrozenPolicyDefaultsMatchAppendix(t *testing.T) {
	template, err := defaultSettingsTemplate()
	require.NoError(t, err)

	const (
		wantQuestion     = "Is `message`, posted in a public Telegram group chat, spam?"
		wantCriteriaSpam = "It promotes, advertises, or offers paid services, paid subscriptions, paid content, donations, crypto wallets, paid promotion of content or accounts, job recruitment, hiring, looking for employees, unsolicited job postings, easy money offers, work-from-home offers with specific payment amounts, VPN promotion, or invitations to join Telegram bots or channels for earnings."
		wantCriteriaHam  = "Ordinary conversation between chat members. Casual discussion or mentioning prices of well-known services and products such as GitHub Copilot, ChatGPT Plus, cloud providers or software tools is NOT spam. Off-topic banter, rudeness, profanity, questions, and links shared as part of a conversation are NOT spam. Only direct selling, promoting, or advertising counts as spam."
	)
	assert.Equal(t, wantQuestion, template.Jev.Question)
	assert.Equal(t, wantCriteriaSpam, template.Jev.CriteriaSpam)
	assert.Equal(t, wantCriteriaHam, template.Jev.CriteriaHam)
}

func TestJevCustomQuestionOverridesDefault(t *testing.T) {
	template, err := defaultSettingsTemplate()
	require.NoError(t, err)

	var opts options
	opts.Jev.Token = "t"
	opts.Jev.Question = "a different question entirely"
	opts.Jev.CriteriaSpam = "custom spam"
	opts.Jev.CriteriaHam = "custom ham"
	opts.Jev.Threshold = 0.5

	got := optToSettings(opts)
	got.ApplyDefaults(template)
	assert.Equal(t, "a different question entirely", got.Jev.Question,
		"an explicit question must replace the default, not merge with it")
	assert.Equal(t, "custom spam", got.Jev.CriteriaSpam)
	require.NoError(t, got.Validate())
}

func TestJevNaNThresholdRejectedFromCLIPath(t *testing.T) {
	var opts options
	opts.Jev.Token = "t"
	opts.Jev.Question = "q"
	opts.Jev.CriteriaSpam = "s"
	opts.Jev.CriteriaHam = "h"
	opts.Jev.Threshold = math.NaN()

	got := optToSettings(opts)
	err := got.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "finite")
}
