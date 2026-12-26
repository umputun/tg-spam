package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	tbapi "github.com/OvyFlash/telegram-bot-api"
	"github.com/fatih/color"
	"github.com/go-pkgz/fileutils"
	"github.com/go-pkgz/lgr"
	"github.com/go-pkgz/rest"
	"github.com/jessevdk/go-flags"
	"github.com/sashabaranov/go-openai"
	"google.golang.org/genai"
	"gopkg.in/natefinch/lumberjack.v2"

	"github.com/umputun/tg-spam/app/bot"
	"github.com/umputun/tg-spam/app/config"
	"github.com/umputun/tg-spam/app/events"
	"github.com/umputun/tg-spam/app/storage"
	"github.com/umputun/tg-spam/app/storage/engine"
	"github.com/umputun/tg-spam/app/webapi"
	"github.com/umputun/tg-spam/lib/tgspam"
	"github.com/umputun/tg-spam/lib/tgspam/plugin"
)

type options struct {
	InstanceID         string `long:"instance-id" env:"INSTANCE_ID" default:"tg-spam" description:"instance id"`
	DataBaseURL        string `long:"db" env:"DB" default:"tg-spam.db" description:"database URL, if empty uses sqlite"`
	ConfigDB           bool   `long:"confdb" env:"CONFDB" description:"load configuration from database"`
	ConfigDBEncryptKey string `long:"confdb-encrypt-key" env:"CONFDB_ENCRYPT_KEY" description:"encryption key for sensitive config values in database"`

	Telegram struct {
		Token        string        `long:"token" env:"TOKEN" description:"telegram bot token"`
		Group        string        `long:"group" env:"GROUP" description:"group name/id"`
		Timeout      time.Duration `long:"timeout" env:"TIMEOUT" default:"30s" description:"http client timeout for telegram" `
		IdleDuration time.Duration `long:"idle" env:"IDLE" default:"30s" description:"idle duration"`
	} `group:"telegram" namespace:"telegram" env-namespace:"TELEGRAM"`

	AdminGroup              string `long:"admin.group" env:"ADMIN_GROUP" description:"admin group name, or channel id"`
	DisableAdminSpamForward bool   `long:"disable-admin-spam-forward" env:"DISABLE_ADMIN_SPAM_FORWARD" description:"disable handling messages forwarded to admin group as spam"`
	AdminNoLinks            bool   `long:"admin.no-links" env:"ADMIN_NO_LINKS" description:"show spam text in admin chat reports without clickable links"`

	TestingIDs []int64 `long:"testing-id" env:"TESTING_ID" env-delim:"," description:"testing ids, allow bot to reply to them"`

	HistoryDuration time.Duration `long:"history-duration" env:"HISTORY_DURATION" default:"24h" description:"history duration"`
	HistoryMinSize  int           `long:"history-min-size" env:"HISTORY_MIN_SIZE" default:"1000" description:"history minimal size to keep"`
	StorageTimeout  time.Duration `long:"storage-timeout" env:"STORAGE_TIMEOUT" default:"0s" description:"storage timeout"`

	Logger struct {
		Enabled    bool   `long:"enabled" env:"ENABLED" description:"enable spam rotated logs"`
		FileName   string `long:"file" env:"FILE"  default:"tg-spam.log" description:"location of spam log"`
		MaxSize    string `long:"max-size" env:"MAX_SIZE" default:"100M" description:"maximum size before it gets rotated"`
		MaxBackups int    `long:"max-backups" env:"MAX_BACKUPS" default:"10" description:"maximum number of old log files to retain"`
	} `group:"logger" namespace:"logger" env-namespace:"LOGGER"`

	SuperUsers          events.SuperUsers `long:"super" env:"SUPER_USER" env-delim:"," description:"super-users"`
	NoSpamReply         bool              `long:"no-spam-reply" env:"NO_SPAM_REPLY" description:"do not reply to spam messages"`
	SuppressJoinMessage bool              `long:"suppress-join-message" env:"SUPPRESS_JOIN_MESSAGE" description:"delete join message if user is kicked out"`

	Delete struct {
		JoinMessages  bool `long:"join-messages" env:"JOIN_MESSAGES" description:"delete join messages immediately"`
		LeaveMessages bool `long:"leave-messages" env:"LEAVE_MESSAGES" description:"delete leave messages immediately"`
	} `group:"delete" namespace:"delete" env-namespace:"DELETE"`

	CAS struct {
		API       string        `long:"api" env:"API" default:"https://api.cas.chat" description:"CAS API"`
		Token     string        `long:"token" env:"TOKEN" description:"CAS API token (Combot API key), disabled if not set"`
		Timeout   time.Duration `long:"timeout" env:"TIMEOUT" default:"5s" description:"CAS timeout"`
		UserAgent string        `long:"user-agent" env:"USER_AGENT" description:"User-Agent header for CAS API requests"`
	} `group:"cas" namespace:"cas" env-namespace:"CAS"`

	Meta struct {
		LinksLimit      int    `long:"links-limit" env:"LINKS_LIMIT" default:"-1" description:"max links in message, disabled by default"`
		MentionsLimit   int    `long:"mentions-limit" env:"MENTIONS_LIMIT" default:"-1" description:"max mentions in message, disabled by default"`
		ImageOnly       bool   `long:"image-only" env:"IMAGE_ONLY" description:"enable image only check"`
		ImageTextLen    int    `long:"image-text-len" env:"IMAGE_TEXT_LEN" default:"0" description:"min text length for image messages, 0 uses min-msg-len"`
		LinksOnly       bool   `long:"links-only" env:"LINKS_ONLY" description:"enable links only check"`
		MentionOnly     bool   `long:"mention-only" env:"MENTION_ONLY" description:"enable mention only check"`
		VideosOnly      bool   `long:"video-only" env:"VIDEO_ONLY" description:"enable video only check"`
		DocumentsOnly   bool   `long:"document-only" env:"DOCUMENT_ONLY" description:"enable document only check"`
		AudiosOnly      bool   `long:"audio-only" env:"AUDIO_ONLY" description:"enable audio only check"`
		ContactOnly     bool   `long:"contact-only" env:"CONTACT_ONLY" description:"enable contact only check"`
		Forward         bool   `long:"forward" env:"FORWARD" description:"enable forward check"`
		Keyboard        bool   `long:"keyboard" env:"KEYBOARD" description:"enable keyboard check"`
		UsernameSymbols string `long:"username-symbols" env:"USERNAME_SYMBOLS" description:"prohibited symbols in username, disabled by default"`
		Giveaway        bool   `long:"giveaway" env:"GIVEAWAY" description:"enable giveaway check"`
		ExternalReply   bool   `long:"external-reply" env:"EXTERNAL_REPLY" description:"enable external reply check"`
		Sticker         bool   `long:"sticker" env:"STICKER" description:"enable sticker check"`
	} `group:"meta" namespace:"meta" env-namespace:"META"`

	OpenAI struct {
		Token              string   `long:"token" env:"TOKEN" description:"openai token, disabled if neither token nor apibase is set"`
		APIBase            string   `long:"apibase" env:"API_BASE" description:"custom openai API base, default is https://api.openai.com/v1"`
		Veto               bool     `long:"veto" env:"VETO" description:"veto mode, confirm detected spam"`
		Prompt             string   `long:"prompt" env:"PROMPT" default:"" description:"openai system prompt, if empty uses builtin default"`
		CustomPrompts      []string `long:"custom-prompt" env:"CUSTOM_PROMPT" env-delim:"," description:"additional custom prompts for specific spam patterns"`
		Model              string   `long:"model" env:"MODEL" default:"gpt-4o-mini" description:"openai model"`
		MaxTokensResponse  int      `long:"max-tokens-response" env:"MAX_TOKENS_RESPONSE" default:"1024" description:"openai max tokens in response"`
		MaxTokensRequest   int      `long:"max-tokens-request" env:"MAX_TOKENS_REQUEST" default:"2048" description:"openai max tokens in request"`
		MaxSymbolsRequest  int      `long:"max-symbols-request" env:"MAX_SYMBOLS_REQUEST" default:"16000" description:"openai max symbols in request, failback if tokenizer failed"`
		RetryCount         int      `long:"retry-count" env:"RETRY_COUNT" default:"1" description:"openai retry count"`
		HistorySize        int      `long:"history-size" env:"HISTORY_SIZE" default:"0" description:"openai history size"`
		ReasoningEffort    string   `long:"reasoning-effort" env:"REASONING_EFFORT" default:"none" choice:"none" choice:"off" choice:"low" choice:"medium" choice:"high" description:"reasoning effort for thinking models, none leaves the model default, off disables thinking"`
		CheckShortMessages bool     `long:"check-short-messages" env:"CHECK_SHORT_MESSAGES" description:"check messages shorter than min-msg-len with OpenAI"`
	} `group:"openai" namespace:"openai" env-namespace:"OPENAI"`

	Gemini struct {
		Token              string   `long:"token" env:"TOKEN" description:"gemini token, disabled if not set"`
		Veto               bool     `long:"veto" env:"VETO" description:"veto mode, confirm detected spam"`
		Prompt             string   `long:"prompt" env:"PROMPT" default:"" description:"gemini system prompt, if empty uses builtin default"`
		CustomPrompts      []string `long:"custom-prompt" env:"CUSTOM_PROMPT" env-delim:"," description:"additional custom prompts for specific spam patterns"`
		Model              string   `long:"model" env:"MODEL" default:"gemma-4-31b-it" description:"gemini model"`
		MaxTokensResponse  int32    `long:"max-tokens-response" env:"MAX_TOKENS_RESPONSE" default:"1024" description:"gemini max tokens in response"`
		MaxSymbolsRequest  int      `long:"max-symbols-request" env:"MAX_SYMBOLS_REQUEST" default:"8192" description:"gemini max symbols in request"`
		RetryCount         int      `long:"retry-count" env:"RETRY_COUNT" default:"1" description:"gemini retry count"`
		HistorySize        int      `long:"history-size" env:"HISTORY_SIZE" default:"0" description:"gemini history size"`
		CheckShortMessages bool     `long:"check-short-messages" env:"CHECK_SHORT_MESSAGES" description:"check messages shorter than min-msg-len with Gemini"`
	} `group:"gemini" namespace:"gemini" env-namespace:"GEMINI"`

	Jev struct {
		Token              string  `long:"token" env:"TOKEN" description:"jev token, disabled if not set"`
		APIBase            string  `long:"apibase" env:"API_BASE" description:"custom jev API base"`
		Veto               bool    `long:"veto" env:"VETO" description:"veto mode, confirm detected spam"`
		Model              string  `long:"model" env:"MODEL" default:"jev-1.13.0" description:"jev model, pinned version not an alias"`
		Question           string  "long:\"question\" env:\"QUESTION\" default:\"Is `message`, posted in a public Telegram group chat, spam?\" description:\"jev spam question\""
		CriteriaSpam       string  `long:"criteria-spam" env:"CRITERIA_SPAM" default:"It promotes, advertises, or offers paid services, paid subscriptions, paid content, donations, crypto wallets, paid promotion of content or accounts, job recruitment, hiring, looking for employees, unsolicited job postings, easy money offers, work-from-home offers with specific payment amounts, VPN promotion, or invitations to join Telegram bots or channels for earnings." description:"jev criteria for spam"`
		CriteriaHam        string  `long:"criteria-ham" env:"CRITERIA_HAM" default:"Ordinary conversation between chat members. Casual discussion or mentioning prices of well-known services and products such as GitHub Copilot, ChatGPT Plus, cloud providers or software tools is NOT spam. Off-topic banter, rudeness, profanity, questions, and links shared as part of a conversation are NOT spam. Only direct selling, promoting, or advertising counts as spam." description:"jev criteria for ham"`
		Threshold          float64 `long:"threshold" env:"THRESHOLD" default:"0.30" description:"spam probability at or above this is spam"`
		MaxSymbolsRequest  int     `long:"max-symbols-request" env:"MAX_SYMBOLS_REQUEST" default:"6000" description:"jev max symbols in request"`
		RetryCount         int     `long:"retry-count" env:"RETRY_COUNT" default:"1" description:"jev retry count"`
		HistorySize        int     `long:"history-size" env:"HISTORY_SIZE" default:"0" description:"jev history size"`
		CheckShortMessages bool    `long:"check-short-messages" env:"CHECK_SHORT_MESSAGES" description:"check messages shorter than min-msg-len with jev"`
		GibberishThreshold float64 `long:"gibberish-threshold" env:"GIBBERISH_THRESHOLD" default:"0" description:"gibberish probability at or above this is spam, 0 disables"`
	} `group:"jev" namespace:"jev" env-namespace:"JEV"`

	LLM struct {
		Consensus      string        `long:"consensus" env:"CONSENSUS" choice:"any" choice:"all" default:"any" description:"how eligible LLMs flip the base decision"`
		RequestTimeout time.Duration `long:"request-timeout" env:"REQUEST_TIMEOUT" default:"30s" description:"timeout for individual LLM requests"`
	} `group:"llm" namespace:"llm" env-namespace:"LLM"`

	LuaPlugins struct {
		Enabled        bool     `long:"enabled" env:"ENABLED" description:"enable Lua plugins"`
		PluginsDir     string   `long:"plugins-dir" env:"PLUGINS_DIR" description:"directory with Lua plugins"`
		EnabledPlugins []string `long:"enabled-plugins" env:"ENABLED_PLUGINS" env-delim:"," description:"list of enabled plugins (by name, without .lua extension)"`
		DynamicReload  bool     `long:"dynamic-reload" env:"DYNAMIC_RELOAD" description:"dynamically reload plugins when they change"`
		Unrestricted   bool     `long:"unrestricted" env:"UNRESTRICTED" description:"give plugins every Lua library, os and io included"`
	} `group:"lua-plugins" namespace:"lua-plugins" env-namespace:"LUA_PLUGINS"`

	AbnormalSpacing struct {
		Enabled                 bool    `long:"enabled" env:"ENABLED" description:"enable abnormal words check"`
		SpaceRatioThreshold     float64 `long:"ratio" env:"RATIO" default:"0.3" description:"the ratio of spaces to all characters in the message"`
		ShortWordRatioThreshold float64 `long:"short-ratio" env:"SHORT_RATIO" default:"0.7" description:"the ratio of short words to all words in the message"`
		ShortWordLen            int     `long:"short-word" env:"SHORT_WORD" default:"3" description:"the length of the word to be considered short"`
		MinWords                int     `long:"min-words" env:"MIN_WORDS" default:"5" description:"the minimum number of words in the message to check"`
	} `group:"space" namespace:"space" env-namespace:"SPACE"`

	Duplicates struct {
		Threshold int           `long:"threshold" env:"THRESHOLD" default:"0" description:"duplicate messages to trigger spam (0=disabled)"`
		Window    time.Duration `long:"window" env:"WINDOW" default:"1h" description:"time window for duplicate detection"`
	} `group:"duplicates" namespace:"duplicates" env-namespace:"DUPLICATES"`

	Reactions struct {
		MaxReactions int           `long:"max-reactions" env:"MAX_REACTIONS" default:"0" description:"max reactions per user in window to trigger spam ban (0=disabled)"`
		Window       time.Duration `long:"window" env:"WINDOW" default:"1h" description:"time window for reaction spam detection"`
	} `group:"reactions" namespace:"reactions" env-namespace:"REACTIONS"`

	Report struct {
		Enabled          bool          `long:"enabled" env:"ENABLED" description:"enable user spam reporting"`
		Threshold        int           `long:"threshold" env:"THRESHOLD" default:"2" description:"number of reports to trigger admin notification"`
		AutoBanThreshold int           `long:"auto-ban-threshold" env:"AUTO_BAN_THRESHOLD" default:"0" description:"auto-ban after N reports (0=disabled, must be >= threshold)"`
		RateLimit        int           `long:"rate-limit" env:"RATE_LIMIT" default:"10" description:"max reports per user per period"`
		RatePeriod       time.Duration `long:"rate-period" env:"RATE_PERIOD" default:"1h" description:"rate limit time period"`
	} `group:"report" namespace:"report" env-namespace:"REPORT"`

	Warn struct {
		Threshold int           `long:"threshold" env:"THRESHOLD" default:"0" description:"auto-ban after N warns within window (0=disabled)"`
		Window    time.Duration `long:"window" env:"WINDOW" default:"720h" description:"sliding window for counting warns"`
	} `group:"warn" namespace:"warn" env-namespace:"WARN"`

	Files struct {
		SamplesDataPath string        `long:"samples" env:"SAMPLES" description:"samples data path, defaults to dynamic data path"`
		DynamicDataPath string        `long:"dynamic" env:"DYNAMIC" default:"data" description:"dynamic data path"`
		WatchInterval   time.Duration `long:"watch-interval" env:"WATCH_INTERVAL" default:"5s" description:"watch interval for dynamic files, deprecated"`
	} `group:"files" namespace:"files" env-namespace:"FILES"`

	SimilarityThreshold float64 `long:"similarity-threshold" env:"SIMILARITY_THRESHOLD" default:"0.5" description:"spam threshold"`
	MinMsgLen           int     `long:"min-msg-len" env:"MIN_MSG_LEN" default:"50" description:"min message length to check"`
	MaxShortMsgCount    int     `long:"max-short-msg-count" env:"MAX_SHORT_MSG_COUNT" default:"0" description:"ban unapproved user after N short messages without graduation (0 disables)"`
	MaxEmoji            int     `long:"max-emoji" env:"MAX_EMOJI" default:"2" description:"max emoji count in message, -1 to disable check"`
	MinSpamProbability  float64 `long:"min-probability" env:"MIN_PROBABILITY" default:"50" description:"min spam probability percent to ban"`
	MultiLangWords      int     `long:"multi-lang" env:"MULTI_LANG" default:"0" description:"number of words in different languages to consider as spam"`
	ProhibitedLangs     string  `long:"prohibited-langs" env:"PROHIBITED_LANGS" default:"" description:"comma-separated prohibited languages or scripts, e.g. chinese,cyrillic (empty disables)"`
	ProhibitedLangsMin  int     `long:"prohibited-langs-min" env:"PROHIBITED_LANGS_MIN" default:"3" description:"min prohibited-script letters in a message to consider as spam"`

	ParanoidMode       bool `long:"paranoid" env:"PARANOID" description:"paranoid mode, check all messages"`
	FirstMessagesCount int  `long:"first-messages-count" env:"FIRST_MESSAGES_COUNT" default:"1" description:"number of first messages to check"`

	AggressiveCleanup      bool `long:"aggressive-cleanup" env:"AGGRESSIVE_CLEANUP" description:"delete all messages from user when banned via /spam command"`
	AggressiveCleanupLimit int  `long:"aggressive-cleanup-limit" env:"AGGRESSIVE_CLEANUP_LIMIT" default:"100" description:"max messages to delete in aggressive cleanup mode"`

	Message struct {
		Startup       string `long:"startup" env:"STARTUP" default:"" description:"startup message"`
		Spam          string `long:"spam" env:"SPAM" default:"this is spam" description:"spam message"`
		Dry           string `long:"dry" env:"DRY" default:"this is spam (dry mode)" description:"spam dry message"`
		Warn          string `long:"warn" env:"WARN" default:"You've violated our rules and this is your first and last warning. Further violations will lead to permanent access denial. Stay compliant or face the consequences!" description:"warning message"`
		Unban         string `long:"unban" env:"UNBAN" default:"" description:"message sent in the chat to the unbanned user"`
		UsernameLabel string `long:"username-label" env:"USERNAME_LABEL" default:"User" description:"used in public messages when bot fails to extract username to mention"`
	} `group:"message" namespace:"message" env-namespace:"MESSAGE"`

	Server struct {
		Enabled    bool   `long:"enabled" env:"ENABLED" description:"enable web server"`
		ListenAddr string `long:"listen" env:"LISTEN" default:":8080" description:"listen address"`
		AuthPasswd string `long:"auth" env:"AUTH" default:"auto" description:"basic auth password"`
		AuthHash   string `long:"auth-hash" env:"AUTH_HASH" default:"" description:"basic auth password hash"`
	} `group:"server" namespace:"server" env-namespace:"SERVER"`

	Training bool `long:"training" env:"TRAINING" description:"training mode, passive spam detection only"`
	SoftBan  bool `long:"soft-ban" env:"SOFT_BAN" description:"soft ban mode, restrict user actions but not ban"`

	HistorySize int    `long:"history-size" env:"LAST_MSGS_HISTORY_SIZE" default:"100" description:"history size"`
	Convert     string `long:"convert" env:"CONVERT" choice:"only" choice:"enabled" choice:"disabled" default:"enabled" description:"convert mode for txt samples and other storage files to DB"`

	MaxBackups int `long:"max-backups" env:"MAX_BACKUPS" default:"10" description:"maximum number of backups to keep, set 0 to disable"`

	Dry   bool `long:"dry" env:"DRY" description:"dry mode, no bans"`
	Dbg   bool `long:"dbg" env:"DEBUG" description:"debug mode"`
	TGDbg bool `long:"tg-dbg" env:"TG_DEBUG" description:"telegram debug mode"`
}

// default file names
const (
	samplesSpamFile   = "spam-samples.txt"
	samplesHamFile    = "ham-samples.txt"
	excludeTokensFile = "exclude-tokens.txt" //nolint:gosec // false positive
	stopWordsFile     = "stop-words.txt"     //nolint:gosec // false positive
	dynamicSpamFile   = "spam-dynamic.txt"
	dynamicHamFile    = "ham-dynamic.txt"
	dataFile          = "tg-spam.db"
)

var revision = "local"

func main() {
	if os.Getenv("GO_FLAGS_COMPLETION") == "" {
		fmt.Printf("tg-spam %s\n", revision)
	}
	var opts options
	p := flags.NewParser(&opts, flags.PrintErrors|flags.PassDoubleDash|flags.HelpFlag)
	p.SubcommandsOptional = true

	// add save-config command
	if _, err := p.AddCommand("save-config", "Save current configuration to database",
		"Saves all current settings to the database for future use with --confdb",
		&struct{}{}); err != nil {
		log.Printf("[ERROR] failed to add save-config command: %v", err)
		os.Exit(1)
	}
	if _, err := p.Parse(); err != nil {
		if !errors.Is(err.(*flags.Error).Type, flags.ErrHelp) {
			log.Printf("[ERROR] cli error: %v", err)
			os.Exit(1)
		}
		os.Exit(2)
	}

	// determine configuration source based on --confdb flag
	var appSettings *config.Settings
	// reloadNormalize captures the same defaults-fill + operational CLI override
	// policy used at startup so POST /config/reload can apply it to a freshly
	// loaded DB blob. nil in non-confdb mode (no reload endpoint exists there).
	var reloadNormalize func(*config.Settings)

	if opts.ConfigDB {
		// database configuration mode - load from database first
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		// build defaults template from CLI struct tags once; same template is
		// used by loadConfigFromDB (to fill partial blobs) and applyCLIOverrides
		// (to distinguish "operator passed default" from "operator opted out")
		defaults, err := defaultSettingsTemplate()
		if err != nil {
			log.Printf("[ERROR] failed to build defaults template: %v", err)
			cancel()
			os.Exit(1) //nolint:gocritic // cancel is called before exit
		}

		// create a new settings instance
		appSettings = config.New()

		// set transient values needed for database connection BEFORE loading
		appSettings.Transient.ConfigDB = opts.ConfigDB
		appSettings.Transient.ConfigDBEncryptKey = opts.ConfigDBEncryptKey
		appSettings.Transient.DataBaseURL = opts.DataBaseURL
		appSettings.InstanceID = opts.InstanceID
		// set DynamicDataPath from opts so makeDB can properly construct the database path
		appSettings.Files.DynamicDataPath = opts.Files.DynamicDataPath

		// load settings from database
		if err := loadConfigFromDB(ctx, appSettings, defaults); err != nil {
			log.Printf("[ERROR] failed to load configuration from database: %v", err)
			cancel()
			os.Exit(1) //nolint:gocritic // cancel is called before exit
		}

		// apply transient values from CLI (these are never stored in DB)
		appSettings.Transient.Dbg = opts.Dbg
		appSettings.Transient.TGDbg = opts.TGDbg
		appSettings.Transient.StorageTimeout = opts.StorageTimeout
		appSettings.Transient.LuaUnrestricted = opts.LuaPlugins.Unrestricted

		// apply explicit CLI overrides for non-transient values
		applyCLIOverrides(appSettings, opts, defaults)

		// build a reload normalizer that mirrors startup's defaults-fill +
		// operational CLI overrides; webapi's loadConfigHandler invokes it
		// after Load so a partial/legacy DB blob plus operator-supplied
		// --files.dynamic / --files.samples / --server.listen / --dry survive
		// POST /config/reload.
		reloadNormalize = func(s *config.Settings) {
			s.ApplyDefaults(defaults)
			applyOperationalCLIOverrides(s, opts, defaults)
			normalizeFilePaths(s)
		}
	} else {
		// traditional mode - CLI is source of truth
		appSettings = optToSettings(opts)
	}

	// setup logger with masked secrets BEFORE any subcommand dispatch so any
	// error wrapping inside saveConfigToDB or later stages benefits from the
	// secret masker. Tokens come directly from the resolved domain settings.
	setupLog(appSettings.Transient.Dbg, collectMaskedSecrets(appSettings)...)

	// handle save-config command (after setupLog so any error output is masked)
	if p.Active != nil && p.Active.Name == "save-config" {
		os.Exit(runSaveConfig(appSettings))
	}

	// dump a copy with the database credentials masked; the live settings keep the original URL
	// because that is what gets handed to the driver. masking through setupLog would not work here,
	// as the secret masker matches literal substrings and the URL may hold a percent-encoded password
	dumpSettings := *appSettings
	dumpSettings.Transient.DataBaseURL = engine.RedactConnURL(appSettings.Transient.DataBaseURL)
	log.Printf("[DEBUG] settings: %+v", &dumpSettings)

	if err := appSettings.Validate(); err != nil {
		log.Fatalf("[ERROR] %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())

	go func() {
		// catch signal and invoke graceful termination
		stop := make(chan os.Signal, 1)
		signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
		<-stop
		log.Printf("[WARN] interrupt signal")
		cancel()
	}()

	// expand, make absolute paths
	normalizeFilePaths(appSettings)

	if err := execute(ctx, appSettings, reloadNormalize); err != nil {
		log.Printf("[ERROR] %v", err)
		os.Exit(1)
	}
}

// validateSettings checks cross-field invariants on resolved settings.
// Returns an error describing the first violation, or nil when settings are
// internally consistent. Called from main once per startup before execute.
// runSaveConfig handles the save-config command: it validates settings first so
// an invalid config (e.g. an unknown prohibited-langs script) is refused before
// it can be persisted and break the next --confdb startup, then writes the config
// to the database. Returns a process exit code: 0 on success, 1 on validation or
// persistence failure.
func runSaveConfig(appSettings *config.Settings) int {
	if err := appSettings.Validate(); err != nil {
		log.Printf("[ERROR] invalid configuration, not saving: %v", err)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := saveConfigToDB(ctx, appSettings); err != nil {
		log.Printf("[ERROR] failed to save configuration to database: %v", err)
		return 1
	}
	return 0
}

// execute runs the main application loop. The reloadNormalize callback, when
// non-nil, is forwarded to webapi so POST /config/reload can reapply startup-
// equivalent defaults-fill and operational CLI overrides on top of the DB blob.
func execute(ctx context.Context, settings *config.Settings, reloadNormalize func(*config.Settings)) error {
	if settings.Dry {
		log.Print("[WARN] dry mode, no actual bans")
	}

	convertOnly := settings.Convert == "only"
	telegramEnabled := settings.IsTelegramEnabled()
	if !settings.Server.Enabled && !convertOnly && !telegramEnabled {
		return errors.New("telegram token and group are required")
	}

	checkVolumeMount(settings) // show warning if dynamic files dir not mounted

	// make samples and dynamic data dirs
	if err := os.MkdirAll(settings.Files.SamplesDataPath, 0o700); err != nil {
		return fmt.Errorf("can't make samples dir, %w", err)
	}

	dataDB, err := makeDB(ctx, settings)
	if err != nil {
		return fmt.Errorf("can't make db, %w", err)
	}

	// make detector with all sample files loaded
	detector := makeDetector(settings)

	// make spam bot
	spamBot, err := makeSpamBot(ctx, settings, dataDB, detector)
	if err != nil {
		return fmt.Errorf("can't make spam bot, %w", err)
	}
	if convertOnly {
		log.Print("[WARN] convert only mode, converting text samples and exit")
		return nil
	}

	// make store and load approved users
	approvedUsersStore, auErr := storage.NewApprovedUsers(ctx, dataDB)
	if auErr != nil {
		return fmt.Errorf("can't make approved users store, %w", auErr)
	}

	count, err := detector.WithUserStorage(approvedUsersStore)
	if err != nil {
		return fmt.Errorf("can't load approved users, %w", err)
	}
	log.Printf("[DEBUG] approved users loaded: %d", count)

	// make locator
	locator, err := storage.NewLocator(ctx, settings.History.Duration, settings.History.MinSize, dataDB)
	if err != nil {
		return fmt.Errorf("can't make locator, %w", err)
	}
	detector.WithMessageCounter(locator)

	// make reports storage if feature is enabled
	var reportsStore *storage.Reports
	if settings.Report.Enabled {
		reportsStore, err = storage.NewReports(ctx, dataDB)
		if err != nil {
			return fmt.Errorf("can't make reports store, %w", err)
		}
	}

	// make warnings storage if warn auto-ban feature is enabled
	var warningsStore *storage.Warnings
	if settings.Warn.Threshold > 0 {
		warningsStore, err = storage.NewWarnings(ctx, dataDB)
		if err != nil {
			return fmt.Errorf("can't make warnings store, %w", err)
		}
	}

	// activate the web server in server-only mode
	if !telegramEnabled {
		// server starts in background goroutine without DM users provider
		if srvErr := activateServer(ctx, settings, spamBot, locator, dataDB, nil, "", reloadNormalize); srvErr != nil {
			return fmt.Errorf("can't activate web server, %w", srvErr)
		}
		log.Printf("[WARN] no telegram token and group set, web server only mode")
		<-ctx.Done()
		return nil
	}

	// make telegram bot
	tbAPI, err := newTelegramBot(ctx, settings.Telegram, tbapi.APIEndpoint, nil)
	if err != nil {
		return err
	}
	tbAPI.Debug = settings.Transient.TGDbg

	// make spam logger writer
	loggerWr, err := makeSpamLogWriter(settings)
	if err != nil {
		return fmt.Errorf("can't make spam log writer, %w", err)
	}
	defer loggerWr.Close()

	// make spam logger
	spamLogger, err := makeSpamLogger(ctx, settings.InstanceID, loggerWr, dataDB)
	if err != nil {
		return fmt.Errorf("can't make spam logger, %w", err)
	}

	// make telegram listener
	tgListener := events.TelegramListener{
		TbAPI:               tbAPI,
		BotUsername:         tbAPI.Self.UserName,
		Group:               settings.Telegram.Group,
		IdleDuration:        settings.Telegram.IdleDuration,
		HTTPTimeout:         settings.Telegram.HTTPTimeout(),
		SuperUsers:          settings.Admin.SuperUsers,
		Bot:                 spamBot,
		StartupMsg:          settings.Message.Startup,
		WarnMsg:             settings.Message.Warn,
		UnbanMsg:            settings.Message.Unban,
		UsernameLabel:       settings.Message.UsernameLabel,
		NoSpamReply:         settings.NoSpamReply,
		SuppressJoinMessage: settings.SuppressJoinMessage,
		DeleteJoinMessages:  settings.Delete.JoinMessages,
		DeleteLeaveMessages: settings.Delete.LeaveMessages,
		SpamLogger:          spamLogger,
		AdminGroup:          settings.Admin.AdminGroup,
		TestingIDs:          settings.Admin.TestingIDs,
		Locator:             locator,
		ReportConfig: events.ReportConfig{
			Storage:          reportsStore,
			Enabled:          settings.Report.Enabled,
			Threshold:        settings.Report.Threshold,
			AutoBanThreshold: settings.Report.AutoBanThreshold,
			RateLimit:        settings.Report.RateLimit,
			RatePeriod:       settings.Report.RatePeriod,
		},
		TrainingMode:            settings.Training,
		SoftBanMode:             settings.SoftBan,
		DisableAdminSpamForward: settings.Admin.DisableAdminSpamForward,
		NoLinks:                 settings.Admin.NoLinks,
		Dry:                     settings.Dry,
		AggressiveCleanup:       settings.AggressiveCleanup,
		AggressiveCleanupLimit:  settings.AggressiveCleanupLimit,
		WarnThreshold:           settings.Warn.Threshold,
		WarnWindow:              settings.Warn.Window,
		Warnings:                warningsStore,
		AdmitDocuments:          settings.Meta.DocumentsOnly,
		AdmitContacts:           settings.Meta.ContactOnly,
		AdmitAudio:              settings.Meta.AudiosOnly,
		AdmitStickers:           settings.Meta.Sticker,
	}

	if settings.Delete.JoinMessages {
		log.Print("[INFO] delete join messages enabled")
	}
	if settings.Delete.LeaveMessages {
		log.Print("[INFO] delete leave messages enabled")
	}

	log.Printf("[DEBUG] telegram listener config: {bot: %s, group: %s, idle: %v, super: %v, admin: %s, "+
		"testing: %v, no-reply: %v, suppress: %v, dry: %v, training: %v}",
		tgListener.BotUsername, tgListener.Group, tgListener.IdleDuration, tgListener.SuperUsers,
		tgListener.AdminGroup, tgListener.TestingIDs, tgListener.NoSpamReply, tgListener.SuppressJoinMessage,
		tgListener.Dry, tgListener.TrainingMode)

	// activate web server if enabled, with DM users provider from the telegram listener
	if settings.Server.Enabled {
		if srvErr := activateServer(ctx, settings, spamBot, locator, dataDB, &tgListener,
			tgListener.BotUsername, reloadNormalize); srvErr != nil {
			return fmt.Errorf("can't activate web server, %w", srvErr)
		}
	}

	// run telegram listener and event processor loop
	if err := tgListener.Do(ctx); err != nil { //nolint:staticcheck // do() runs infinite loop, always returns error on exit
		return fmt.Errorf("telegram listener failed, %w", err)
	}
	return nil
}

func newTelegramBot(ctx context.Context, settings config.TelegramSettings, endpoint string,
	transport http.RoundTripper) (*tbapi.BotAPI, error) {
	client := &http.Client{Transport: transport, Timeout: settings.HTTPTimeout()}
	var api *tbapi.BotAPI
	err := events.RetryTelegramLookup(ctx, "get bot identity", func() error {
		var err error
		api, err = tbapi.NewBotAPIWithOptions(settings.Token,
			tbapi.WithAPIEndpoint(endpoint),
			tbapi.WithHTTPClient(client),
			tbapi.WithLogger(telegramLogger{log.Default()}),
		)
		if err != nil {
			return fmt.Errorf("getMe: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("can't make telegram bot: %w", err)
	}
	return api, nil
}

type telegramLogger struct{ *log.Logger }

func (l telegramLogger) Printf(format string, args ...any) {
	// the SDK labels everything DEBUG, including the poll failure that shows the bot stopped receiving updates
	format = strings.TrimPrefix(format, "[DEBUG] ")
	level := "[INFO]"
	if strings.HasPrefix(format, "Failed to get updates") {
		level = "[WARN]"
	}
	l.Logger.Printf(level+" telegram: "+format, args...)
}

// makeDB creates database connection based on the settings model
func makeDB(ctx context.Context, settings *config.Settings) (*engine.SQL, error) {
	if settings.Transient.DataBaseURL == "" {
		return nil, errors.New("empty database URL")
	}
	dbURL := settings.Transient.DataBaseURL

	// if dbURL has no path separator, assume it is a file name and add dynamic data path for sqlite
	if !strings.Contains(dbURL, "/") && !strings.Contains(dbURL, "\\") {
		dbURL = filepath.Join(settings.Files.DynamicDataPath, dbURL)
	}
	log.Printf("[DEBUG] data db: %s", engine.RedactConnURL(dbURL))

	db, err := engine.New(ctx, dbURL, settings.InstanceID)
	if err != nil {
		return nil, fmt.Errorf("can't make db %s, %w", engine.RedactConnURL(settings.Transient.DataBaseURL), err)
	}

	// backup db on version change for sqlite
	if db.Type() == engine.Sqlite {
		// get file name from dbURL for sqlite
		dbFile := dbURL
		dbFile = strings.TrimPrefix(dbFile, "file://")
		dbFile = strings.TrimPrefix(dbFile, "file:")

		// make backup of db on version change for sqlite
		if settings.MaxBackups > 0 {
			if err := backupDB(dbFile, revision, settings.MaxBackups); err != nil {
				return nil, fmt.Errorf("backup on version change failed, %w", err)
			}
		} else {
			log.Print("[WARN] database backups disabled")
		}
	}
	return db, nil
}

// checkVolumeMount checks if dynamic files location mounted in docker and shows warning if not
// returns true if running not in docker or dynamic files dir mounted
func checkVolumeMount(settings *config.Settings) (ok bool) {
	if os.Getenv("TGSPAM_IN_DOCKER") != "1" {
		return true
	}
	log.Printf("[DEBUG] running in docker")
	warnMsg := fmt.Sprintf("dynamic files dir %q is not mounted, changes will be lost on container restart",
		settings.Files.DynamicDataPath)

	// check if dynamic files dir not present. This means it is not mounted
	_, err := os.Stat(settings.Files.DynamicDataPath)
	if err != nil {
		log.Printf("[WARN] %s", warnMsg)
		// no dynamic files dir, no need to check further
		return false
	}

	// check if .not_mounted file missing, this means it is mounted
	if _, err = os.Stat(filepath.Join(settings.Files.DynamicDataPath, ".not_mounted")); err != nil {
		return true
	}

	// if .not_mounted file present, it can be mounted anyway with docker named volumes
	output, err := exec.Command("mount").Output()
	if err != nil {
		log.Printf("[WARN] %s, can't check mount: %v", warnMsg, err)
		return true
	}
	// check if the output contains the specified directory
	for line := range strings.SplitSeq(string(output), "\n") {
		if strings.Contains(line, settings.Files.DynamicDataPath) {
			return true
		}
	}

	log.Printf("[WARN] %s", warnMsg)
	return false
}

func activateServer(ctx context.Context, settings *config.Settings, sf *bot.SpamFilter, loc *storage.Locator,
	db *engine.SQL, dmUsersProvider webapi.DMUsersProvider, botUsername string,
	reloadNormalize func(*config.Settings)) (err error) {
	// safety net: when --confdb leaves the web UI without any auth material, fall
	// back to generating a random password (matches legacy behavior where CLI
	// default --server.auth=auto would trigger random-password generation)
	applyAutoAuthFallback(settings)

	// handle authentication - always use bcrypt hash for security
	authPasswd := settings.Transient.WebAuthPasswd
	authHash := settings.Server.AuthHash

	// if hash is provided, use it directly
	if authHash != "" {
		log.Printf("[INFO] using provided bcrypt hash for authentication")
	} else if authPasswd != "" {
		// generate hash from password if no hash but password is provided
		// generateAuthHash handles the "auto" password case internally
		authHash, err = generateAuthHash(authPasswd)
		if err != nil {
			return fmt.Errorf("can't handle authentication setup: %w", err)
		}
		// store the hash directly in the Server settings domain
		settings.Server.AuthHash = authHash
	}
	// when neither hash nor password is provided, auth will be disabled

	// make store and load approved users
	detectedSpamStore, dsErr := storage.NewDetectedSpam(ctx, db)
	if dsErr != nil {
		return fmt.Errorf("can't make detected spam store, %w", dsErr)
	}

	// create settings store for database access if config DB mode is enabled
	var settingsStore *config.Store
	if settings.Transient.ConfigDB {
		store, err := makeSettingsStore(ctx, db, settings)
		if err != nil {
			return err
		}
		settingsStore = store
	}

	// make dictionary store for webapi
	dictionaryStore, dictErr := storage.NewDictionary(ctx, db)
	if dictErr != nil {
		return fmt.Errorf("can't make dictionary store, %w", dictErr)
	}

	cfg := webapi.Config{
		ListenAddr:      settings.Server.ListenAddr,
		Detector:        sf.Detector,
		SpamFilter:      sf,
		Locator:         loc,
		DetectedSpam:    detectedSpamStore,
		Dictionary:      dictionaryStore,
		StorageEngine:   db, // add database engine for backup functionality
		DMUsersProvider: dmUsersProvider,
		AuthUser:        settings.Server.AuthUser, // optional basic auth user (defaults to "tg-spam" when empty)
		AuthHash:        authHash,                 // use the hash (either from options or generated)
		Version:         revision,
		Dbg:             settings.Transient.Dbg,
		BotUsername:     botUsername,
		AppSettings:     settings,
		ConfigDBMode:    settings.Transient.ConfigDB, // indicate we're running with database config
		// applies startup-equivalent defaults-fill + operational CLI overrides on /config/reload
		ReloadNormalize: reloadNormalize,
	}
	if settingsStore != nil {
		cfg.SettingsStore = settingsStore // avoid nil-interface-wrapping-nil-pointer trap
	}
	srv := webapi.NewServer(cfg)

	go func() {
		if err := srv.Run(ctx); err != nil {
			log.Printf("[ERROR] web server failed, %v", err)
		}
	}()
	return nil
}

// collectMaskedSecrets gathers every value setupLog must redact from log output. A credential
// missing from this list is printed in clear by the %+v settings dump below it.
func collectMaskedSecrets(appSettings *config.Settings) []string {
	// ORDER MATTERS. lgr.hideSecrets calls bytes.ReplaceAll once per secret in slice order, so a
	// longer secret must come before any shorter secret it contains, or only the shorter part is
	// redacted: masking an encrypt key "k" before a password "k-9" leaves "******-9" in the log.
	// The web password stays ahead of the auth hash and the encrypt key for exactly that reason.
	masked := []string{}
	add := func(secret string) {
		if secret != "" {
			masked = append(masked, secret)
		}
	}
	add(appSettings.Telegram.Token)
	add(appSettings.OpenAI.Token)
	add(appSettings.Gemini.Token)
	add(appSettings.Jev.Token)
	add(appSettings.CAS.Token)
	// the auto-generated password is printed for the operator, so it is not masked
	if appSettings.Transient.WebAuthPasswd != "auto" {
		add(appSettings.Transient.WebAuthPasswd)
	}
	add(appSettings.Server.AuthHash)
	add(appSettings.Transient.ConfigDBEncryptKey)
	return masked
}

// makeDetector creates spam detector with all checkers and updaters
// it loads samples and dynamic files
func makeDetector(settings *config.Settings) *tgspam.Detector {
	if settings.IsCASEnabled() && settings.CAS.Token == "" {
		log.Printf("[WARN] CAS check disabled: CAS API requires a token, set --cas.token or CAS_TOKEN to your Combot API key")
	}
	detectorConfig := tgspam.Config{
		MaxAllowedEmoji:     settings.MaxEmoji,
		MinMsgLen:           settings.MinMsgLen,
		MaxShortMsgCount:    settings.MaxShortMsgCount,
		SimilarityThreshold: settings.SimilarityThreshold,
		MinSpamProbability:  settings.MinSpamProbability,
		CasAPI:              settings.CAS.API,
		CasToken:            settings.CAS.Token,
		CasUserAgent:        settings.CAS.UserAgent,
		HTTPClient:          &http.Client{Timeout: settings.CAS.Timeout},
		FirstMessageOnly:    !settings.ParanoidMode,
		FirstMessagesCount:  settings.FirstMessagesCount,
		JevVeto:             settings.Jev.Veto,
		JevHistorySize:      settings.Jev.HistorySize,
		OpenAIVeto:          settings.OpenAI.Veto,
		OpenAIHistorySize:   settings.OpenAI.HistorySize, // how many last requests sent to openai
		GeminiVeto:          settings.Gemini.Veto,
		GeminiHistorySize:   settings.Gemini.HistorySize, // how many last requests sent to gemini
		LLMConsensus:        tgspam.LLMConsensusMode(settings.LLM.Consensus),
		LLMRequestTimeout:   settings.LLM.RequestTimeout,
		MultiLangWords:      settings.MultiLangWords,
		HistorySize:         settings.History.Size, // how many last request stored in memory
	}

	// prohibited scripts are validated earlier in Settings.Validate (log.Fatalf on a bad
	// name), so this cannot fail in normal startup; handle the error defensively anyway —
	// on error the resolver returns a nil map, which disables the check.
	prohibitedScripts, err := tgspam.ResolveProhibitedScripts(strings.Split(settings.ProhibitedLangs, ","))
	if err != nil {
		log.Printf("[WARN] failed to resolve prohibited scripts %q: %v; prohibited-language check disabled",
			settings.ProhibitedLangs, err)
	}
	detectorConfig.ProhibitedScripts = prohibitedScripts
	detectorConfig.ProhibitedLangsMin = settings.ProhibitedLangsMin
	if len(prohibitedScripts) > 0 {
		log.Printf("[INFO] prohibited languages check enabled, langs: %q, min letters: %d",
			settings.ProhibitedLangs, settings.ProhibitedLangsMin)
	}

	// FirstMessagesCount and ParanoidMode are mutually exclusive.
	// ParanoidMode still here for backward compatibility only.
	if settings.FirstMessagesCount > 0 { // if FirstMessagesCount is set, FirstMessageOnly is enforced
		detectorConfig.FirstMessageOnly = true
	}
	if settings.ParanoidMode { // if ParanoidMode is set, FirstMessagesCount is ignored
		detectorConfig.FirstMessageOnly = false
		detectorConfig.FirstMessagesCount = 0
	}
	if settings.Transient.StorageTimeout > 0 { // if StorageTimeout is non-zero, set it. If zero, storage timeout is disabled
		detectorConfig.StorageTimeout = settings.Transient.StorageTimeout
	}

	// set duplicate detection config
	detectorConfig.DuplicateDetection.Threshold = settings.Duplicates.Threshold
	detectorConfig.DuplicateDetection.Window = settings.Duplicates.Window
	if settings.Duplicates.Threshold > 0 {
		log.Printf("[INFO] duplicate messages check enabled, threshold: %d, window: %v",
			settings.Duplicates.Threshold, settings.Duplicates.Window)
	}

	detectorConfig.ReactionSpam.MaxReactions = settings.Reactions.MaxReactions
	detectorConfig.ReactionSpam.Window = settings.Reactions.Window
	if settings.Reactions.MaxReactions > 0 {
		log.Printf("[INFO] reaction spam detection enabled, max reactions: %d, window: %v",
			settings.Reactions.MaxReactions, settings.Reactions.Window)
	}

	detector := tgspam.NewDetector(detectorConfig)

	if settings.IsOpenAIEnabled() {
		log.Printf("[WARN] openai enabled")
		openAIConfig := tgspam.OpenAIConfig{
			SystemPrompt:                 settings.OpenAI.Prompt,
			CustomPrompts:                settings.OpenAI.CustomPrompts,
			Model:                        settings.OpenAI.Model,
			MaxTokensResponse:            settings.OpenAI.MaxTokensResponse,
			MaxTokensRequest:             settings.OpenAI.MaxTokensRequest,
			MaxSymbolsRequest:            settings.OpenAI.MaxSymbolsRequest,
			RetryCount:                   settings.OpenAI.RetryCount,
			ReasoningEffort:              settings.OpenAI.ReasoningEffort,
			CheckShortMessagesWithOpenAI: settings.OpenAI.CheckShortMessages,
		}

		openaiConfig := openai.DefaultConfig(settings.OpenAI.Token)
		if settings.OpenAI.APIBase != "" {
			openaiConfig.BaseURL = settings.OpenAI.APIBase
		}
		log.Printf("[DEBUG] openai config: %+v", openAIConfig)

		detector.WithOpenAIChecker(openai.NewClientWithConfig(openaiConfig), openAIConfig)
	}

	if settings.Gemini.Token != "" {
		log.Printf("[WARN] gemini enabled")
		geminiConfig := tgspam.GeminiConfig{
			SystemPrompt:       settings.Gemini.Prompt,
			CustomPrompts:      settings.Gemini.CustomPrompts,
			Model:              settings.Gemini.Model,
			MaxOutputTokens:    settings.Gemini.MaxTokensResponse,
			MaxSymbolsRequest:  settings.Gemini.MaxSymbolsRequest,
			RetryCount:         settings.Gemini.RetryCount,
			CheckShortMessages: settings.Gemini.CheckShortMessages,
		}

		client, err := genai.NewClient(context.Background(), &genai.ClientConfig{
			APIKey:  settings.Gemini.Token,
			Backend: genai.BackendGeminiAPI,
			// aliases like gemini-flash-latest and some preview models are not available on v1, the library default
			HTTPOptions: genai.HTTPOptions{APIVersion: "v1beta"},
		})
		if err != nil {
			log.Fatalf("[ERROR] failed to create gemini client: %v", err)
		}
		log.Printf("[DEBUG] gemini config: %+v", geminiConfig)
		detector.WithGeminiChecker(client.Models, geminiConfig)
	}

	if settings.IsJevEnabled() {
		log.Printf("[WARN] jev enabled")
		jevConfig := tgspam.JevConfig{
			Token:              settings.Jev.Token,
			APIBase:            settings.Jev.APIBase,
			Model:              settings.Jev.Model,
			Question:           settings.Jev.Question,
			CriteriaSpam:       settings.Jev.CriteriaSpam,
			CriteriaHam:        settings.Jev.CriteriaHam,
			Threshold:          settings.Jev.Threshold,
			MaxSymbolsRequest:  settings.Jev.MaxSymbolsRequest,
			RetryCount:         settings.Jev.RetryCount,
			CheckShortMessages: settings.Jev.CheckShortMessages,
			GibberishThreshold: settings.Jev.GibberishThreshold,
		}
		// jev gets its own client: Config.HTTPClient carries settings.CAS.Timeout, which would
		// impose a CAS deadline on LLM calls. The per-request deadline comes from the detector's
		// LLM context, threaded through NewRequestWithContext.
		if err := detector.WithJevChecker(&http.Client{}, jevConfig); err != nil {
			log.Fatalf("[ERROR] %v", err)
		}
	}

	if settings.AbnormalSpace.Enabled {
		log.Printf("[INFO] words spacing check enabled")
		detector.AbnormalSpacing.Enabled = true
		detector.AbnormalSpacing.ShortWordLen = settings.AbnormalSpace.ShortWordLen
		detector.AbnormalSpacing.ShortWordRatioThreshold = settings.AbnormalSpace.ShortWordRatioThreshold
		detector.AbnormalSpacing.SpaceRatioThreshold = settings.AbnormalSpace.SpaceRatioThreshold
		detector.AbnormalSpacing.MinWordsCount = settings.AbnormalSpace.MinWords
	}

	metaChecks := []tgspam.MetaCheck{}
	if settings.Meta.ImageOnly {
		imageTextLen := settings.MinMsgLen
		if settings.Meta.ImageTextLen > 0 {
			imageTextLen = settings.Meta.ImageTextLen
		}
		log.Printf("[INFO] image only check enabled, min text len: %d", imageTextLen)
		metaChecks = append(metaChecks, tgspam.ImagesCheck(imageTextLen))
	}
	if settings.Meta.VideosOnly {
		log.Printf("[INFO] videos only check enabled, min text len: %d", settings.MinMsgLen)
		metaChecks = append(metaChecks, tgspam.VideosCheck(settings.MinMsgLen))
	}
	if settings.Meta.AudiosOnly {
		log.Printf("[INFO] audio only check enabled, min text len: %d", settings.MinMsgLen)
		metaChecks = append(metaChecks, tgspam.AudioCheck(settings.MinMsgLen))
	}
	if settings.Meta.DocumentsOnly {
		log.Printf("[INFO] documents only check enabled, min text len: %d", settings.MinMsgLen)
		metaChecks = append(metaChecks, tgspam.DocumentsCheck(settings.MinMsgLen))
	}
	if settings.Meta.LinksLimit >= 0 {
		log.Printf("[INFO] links check enabled, limit: %d", settings.Meta.LinksLimit)
		metaChecks = append(metaChecks, tgspam.LinksCheck(settings.Meta.LinksLimit))
	}
	if settings.Meta.MentionsLimit >= 0 {
		log.Printf("[INFO] mentions check enabled, limit: %d", settings.Meta.MentionsLimit)
		metaChecks = append(metaChecks, tgspam.MentionsCheck(settings.Meta.MentionsLimit))
	}
	if settings.Meta.LinksOnly {
		log.Printf("[INFO] links only check enabled")
		metaChecks = append(metaChecks, tgspam.LinkOnlyCheck())
	}
	if settings.Meta.MentionOnly {
		log.Printf("[INFO] mention only check enabled")
		metaChecks = append(metaChecks, tgspam.MentionOnlyCheck())
	}
	if settings.Meta.Forward {
		log.Printf("[INFO] forward check enabled")
		metaChecks = append(metaChecks, tgspam.ForwardedCheck())
	}
	if settings.Meta.Keyboard {
		log.Printf("[INFO] keyboard check enabled")
		metaChecks = append(metaChecks, tgspam.KeyboardCheck())
	}
	if settings.Meta.ContactOnly {
		log.Printf("[INFO] contact only check enabled")
		metaChecks = append(metaChecks, tgspam.ContactCheck())
	}
	if settings.Meta.Sticker {
		log.Printf("[INFO] sticker check enabled")
		metaChecks = append(metaChecks, tgspam.StickerCheck())
	}
	if settings.Meta.UsernameSymbols != "" {
		log.Printf("[INFO] username symbols check enabled, prohibited symbols: %q", settings.Meta.UsernameSymbols)
		metaChecks = append(metaChecks, tgspam.UsernameSymbolsCheck(settings.Meta.UsernameSymbols))
	}
	if settings.Meta.Giveaway {
		log.Printf("[INFO] giveaway check enabled")
		metaChecks = append(metaChecks, tgspam.GiveawayCheck())
	}
	if settings.Meta.ExternalReply {
		log.Printf("[INFO] external reply check enabled")
		metaChecks = append(metaChecks, tgspam.ExternalReplyCheck())
	}
	detector.WithMetaChecks(metaChecks...)

	log.Printf("[DEBUG] detector config: %+v", detectorConfig)

	// initialize Lua plugins if enabled
	if settings.LuaPlugins.Enabled {
		initLuaPlugins(detector, settings)
	}

	return detector
}

// initLuaPlugins initializes Lua plugin engine and configures it
func initLuaPlugins(detector *tgspam.Detector, settings *config.Settings) {
	// copy Lua plugin settings to detector config
	detector.LuaPlugins.Enabled = true
	detector.LuaPlugins.PluginsDir = settings.LuaPlugins.PluginsDir
	detector.LuaPlugins.EnabledPlugins = settings.LuaPlugins.EnabledPlugins
	detector.LuaPlugins.DynamicReload = settings.LuaPlugins.DynamicReload

	// create and initialize the plugin engine
	var engineOpts []plugin.Option
	if settings.Transient.LuaUnrestricted {
		log.Print("[WARN] lua plugins run with every Lua library, os and io included")
		engineOpts = append(engineOpts, plugin.WithUnrestrictedLibs())
	}
	luaEngine := plugin.NewChecker(engineOpts...)
	if err := detector.WithLuaEngine(luaEngine); err != nil {
		log.Printf("[WARN] failed to initialize Lua plugins: %v", err)
		return
	}

	// log successful initialization
	log.Printf("[INFO] lua plugins enabled from directory: %s", settings.LuaPlugins.PluginsDir)

	// log which plugins are enabled
	if len(settings.LuaPlugins.EnabledPlugins) > 0 {
		log.Printf("[INFO] enabled Lua plugins: %v", settings.LuaPlugins.EnabledPlugins)
	} else {
		log.Print("[INFO] all Lua plugins from directory are enabled")
	}

	// log if dynamic reloading is enabled
	if settings.LuaPlugins.DynamicReload {
		log.Print("[INFO] dynamic reloading of Lua plugins enabled")
	}
}

func makeSpamBot(ctx context.Context, settings *config.Settings, dataDB *engine.SQL,
	detector *tgspam.Detector) (*bot.SpamFilter, error) {
	if dataDB == nil || detector == nil {
		return nil, errors.New("nil datadb or detector")
	}

	// make samples store
	samplesStore, err := storage.NewSamples(ctx, dataDB)
	if err != nil {
		return nil, fmt.Errorf("can't make samples store, %w", err)
	}
	if err = migrateSamples(ctx, settings, samplesStore); err != nil {
		return nil, fmt.Errorf("can't migrate samples, %w", err)
	}

	// make dictionary store
	dictionaryStore, err := storage.NewDictionary(ctx, dataDB)
	if err != nil {
		return nil, fmt.Errorf("can't make dictionary store, %w", err)
	}
	if err := migrateDicts(ctx, settings, dictionaryStore); err != nil {
		return nil, fmt.Errorf("can't migrate dictionary, %w", err)
	}

	spamBotParams := bot.SpamConfig{
		GroupID:      settings.InstanceID,
		SamplesStore: samplesStore,
		DictStore:    dictionaryStore,
		SpamMsg:      settings.Message.Spam,
		SpamDryMsg:   settings.Message.Dry,
		Dry:          settings.Dry,
	}
	spamBot := bot.NewSpamFilter(detector, spamBotParams)
	log.Printf("[DEBUG] spam bot config: %+v", spamBotParams)

	if err := spamBot.ReloadSamples(); err != nil {
		return nil, fmt.Errorf("can't reload samples, %w", err)
	}

	// set detector samples updaters
	detector.WithSpamUpdater(storage.NewSampleUpdater(samplesStore, storage.SampleTypeSpam, settings.Transient.StorageTimeout))
	detector.WithHamUpdater(storage.NewSampleUpdater(samplesStore, storage.SampleTypeHam, settings.Transient.StorageTimeout))

	return spamBot, nil
}

// normalizeFilePaths expands ~ and makes file paths absolute, applying the
// empty-samples-path fallback so SamplesDataPath inherits DynamicDataPath when
// the operator left it unset. Called at startup and from the reloadNormalize
// closure so POST /config/reload yields the same path shape as startup.
func normalizeFilePaths(s *config.Settings) {
	s.Files.DynamicDataPath = expandPath(s.Files.DynamicDataPath)
	if s.Files.SamplesDataPath == "" {
		s.Files.SamplesDataPath = s.Files.DynamicDataPath
		return
	}
	s.Files.SamplesDataPath = expandPath(s.Files.SamplesDataPath)
}

// expandPath expands ~ to home dir and makes the absolute path
func expandPath(path string) string {
	if path == "" {
		return ""
	}
	if path[0] == '~' {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		return filepath.Join(home, path[1:])
	}
	ep, err := filepath.Abs(path)
	if err != nil {
		return path
	}
	return ep
}

type nopWriteCloser struct{ io.Writer }

func (n nopWriteCloser) Close() error { return nil }

// makeSpamLogger creates spam logger to keep reports about spam messages
// it writes json lines to the provided writer
func makeSpamLogger(ctx context.Context, gid string, wr io.Writer, dataDB *engine.SQL) (events.SpamLogger, error) {
	// make store and load approved users
	detectedSpamStore, auErr := storage.NewDetectedSpam(ctx, dataDB)
	if auErr != nil {
		return nil, fmt.Errorf("can't make approved users store, %w", auErr)
	}

	logWr := events.SpamLoggerFunc(func(msg *bot.Message, response *bot.Response) {
		userName := msg.From.Username
		if userName == "" {
			userName = msg.From.DisplayName
		}
		// write to log file
		text := strings.ReplaceAll(msg.Text, "\n", " ")
		text = strings.TrimSpace(text)
		log.Printf("[DEBUG] spam detected from %v, text: %s", msg.From, text)
		m := struct {
			TimeStamp   string `json:"ts"`
			DisplayName string `json:"display_name"`
			UserName    string `json:"user_name"`
			UserID      int64  `json:"user_id"`
			Text        string `json:"text"`
		}{
			TimeStamp:   time.Now().In(time.Local).Format(time.RFC3339),
			DisplayName: msg.From.DisplayName,
			UserName:    msg.From.Username,
			UserID:      msg.From.ID,
			Text:        text,
		}
		line, err := json.Marshal(&m)
		if err != nil {
			log.Printf("[WARN] can't marshal json, %v", err)
			return
		}
		if _, err := wr.Write(append(line, '\n')); err != nil {
			log.Printf("[WARN] can't write to log, %v", err)
		}

		// write to db store
		rec := storage.DetectedSpamInfo{
			Text:      text,
			UserID:    msg.From.ID,
			UserName:  userName,
			Timestamp: time.Now().In(time.Local),
			GID:       gid,
		}
		if err := detectedSpamStore.Write(ctx, rec, response.CheckResults); err != nil {
			log.Printf("[WARN] can't write to db, %v", err)
		}
	})

	return logWr, nil
}

// makeSpamLogWriter creates spam log writer to keep reports about spam messages
// it parses settings and makes lumberjack logger with rotation
func makeSpamLogWriter(settings *config.Settings) (accessLog io.WriteCloser, err error) {
	if !settings.Logger.Enabled {
		return nopWriteCloser{io.Discard}, nil
	}

	sizeParse := func(inp string) (uint64, error) {
		if inp == "" {
			return 0, errors.New("empty value")
		}
		for i, sfx := range []string{"k", "m", "g", "t"} {
			if strings.HasSuffix(inp, strings.ToUpper(sfx)) || strings.HasSuffix(inp, strings.ToLower(sfx)) {
				val, err := strconv.Atoi(inp[:len(inp)-1])
				if err != nil {
					return 0, fmt.Errorf("can't parse %s: %w", inp, err)
				}
				return uint64(float64(val) * math.Pow(float64(1024), float64(i+1))), nil
			}
		}
		return strconv.ParseUint(inp, 10, 64)
	}

	maxSize, perr := sizeParse(settings.Logger.MaxSize)
	if perr != nil {
		return nil, fmt.Errorf("can't parse logger MaxSize: %w", perr)
	}

	maxSize /= 1048576

	log.Printf("[INFO] logger enabled for %s, max size %dM", settings.Logger.FileName, maxSize)
	return &lumberjack.Logger{
		Filename:   settings.Logger.FileName,
		MaxSize:    int(maxSize), //nolint:gosec // size in MB not that big to cause overflow
		MaxBackups: settings.Logger.MaxBackups,
		Compress:   true,
		LocalTime:  true,
	}, nil
}

// migrateSamples runs migrations from legacy text files samples to db, if such files found
func migrateSamples(ctx context.Context, settings *config.Settings, samplesDB *storage.Samples) error {
	if settings.Convert == "disabled" {
		log.Print("[DEBUG] samples migration disabled")
		return nil
	}
	migrateSamples := func(file string, sampleType storage.SampleType, origin storage.SampleOrigin) (*storage.SamplesStats, error) {
		if _, err := os.Stat(file); err != nil {
			log.Printf("[DEBUG] samples file %s not found, skip", file)
			return &storage.SamplesStats{}, nil
		}
		fh, err := os.Open(file) //nolint:gosec // file path is controlled by the app
		if err != nil {
			return nil, fmt.Errorf("can't open samples file, %w", err)
		}
		defer fh.Close()
		stats, err := samplesDB.Import(ctx, sampleType, origin, fh, true) // clean records before import
		if err != nil {
			return nil, fmt.Errorf("can't load samples, %w", err)
		}
		if err := fh.Close(); err != nil {
			return nil, fmt.Errorf("can't close samples file, %w", err)
		}
		if err := os.Rename(file, file+".loaded"); err != nil {
			return nil, fmt.Errorf("can't rename samples file, %w", err)
		}
		return stats, nil
	}

	if samplesDB == nil {
		return errors.New("samples db is nil")
	}

	// migrate preset spam samples if files exist
	spamPresetFile := filepath.Join(settings.Files.SamplesDataPath, samplesSpamFile)
	s, err := migrateSamples(spamPresetFile, storage.SampleTypeSpam, storage.SampleOriginPreset)
	if err != nil {
		return fmt.Errorf("can't migrate spam preset samples, %w", err)
	}
	if s.PresetHam > 0 {
		log.Printf("[DEBUG] spam preset samples loaded: %s", s)
	}

	// migrate preset ham samples if files exist
	hamPresetFile := filepath.Join(settings.Files.SamplesDataPath, samplesHamFile)
	s, err = migrateSamples(hamPresetFile, storage.SampleTypeHam, storage.SampleOriginPreset)
	if err != nil {
		return fmt.Errorf("can't migrate ham preset samples, %w", err)
	}
	if s.PresetHam > 0 {
		log.Printf("[DEBUG] ham preset samples loaded: %s", s)
	}

	// migrate dynamic spam samples if files exist
	dynSpamFile := filepath.Join(settings.Files.DynamicDataPath, dynamicSpamFile)
	s, err = migrateSamples(dynSpamFile, storage.SampleTypeSpam, storage.SampleOriginUser)
	if err != nil {
		return fmt.Errorf("can't migrate spam dynamic samples, %w", err)
	}
	if s.UserSpam > 0 {
		log.Printf("[DEBUG] spam dynamic samples loaded: %s", s)
	}

	// migrate dynamic ham samples if files exist
	dynHamFile := filepath.Join(settings.Files.DynamicDataPath, dynamicHamFile)
	s, err = migrateSamples(dynHamFile, storage.SampleTypeHam, storage.SampleOriginUser)
	if err != nil {
		return fmt.Errorf("can't migrate ham dynamic samples, %w", err)
	}
	if s.UserHam > 0 {
		log.Printf("[DEBUG] ham dynamic samples loaded: %s", s)
	}

	if s.TotalHam > 0 || s.TotalSpam > 0 {
		log.Printf("[INFO] samples migration done: %s", s)
	}
	return nil
}

// migrateDicts runs migrations from legacy dictionary text files to db, if needed
func migrateDicts(ctx context.Context, settings *config.Settings, dictDB *storage.Dictionary) error {
	if settings.Convert == "disabled" {
		log.Print("[DEBUG] dictionary migration disabled")
		return nil
	}

	migrateDict := func(file string, dictType storage.DictionaryType) (*storage.DictionaryStats, error) {
		if _, err := os.Stat(file); err != nil {
			log.Printf("[DEBUG] dictionary file %s not found, skip", file)
			return &storage.DictionaryStats{}, nil
		}
		replay, err := dictReplay(ctx, dictDB, file, dictType)
		if err != nil {
			return nil, err
		}
		if replay {
			log.Printf("[INFO] dictionary file %s is unchanged since its last import, keep %s entries", file, dictType)
			if renameErr := os.Rename(file, file+".loaded"); renameErr != nil {
				return nil, fmt.Errorf("can't rename dictionary file, %w", renameErr)
			}
			return &storage.DictionaryStats{}, nil
		}
		fh, err := os.Open(file) //nolint:gosec // file path is controlled by the app
		if err != nil {
			return nil, fmt.Errorf("can't open dictionary file, %w", err)
		}
		defer fh.Close()
		stats, err := dictDB.Import(ctx, dictType, fh, true) // clean records before import
		if err != nil {
			return nil, fmt.Errorf("can't load dictionary, %w", err)
		}
		if err := fh.Close(); err != nil {
			return nil, fmt.Errorf("can't close dictionary file, %w", err)
		}
		if err := os.Rename(file, file+".loaded"); err != nil {
			return nil, fmt.Errorf("can't rename dictionary file, %w", err)
		}
		return stats, nil
	}

	if dictDB == nil {
		return errors.New("dictionary db is nil")
	}

	// migrate stop-words if files exist
	stopWordsFile := filepath.Join(settings.Files.SamplesDataPath, stopWordsFile)
	s, err := migrateDict(stopWordsFile, storage.DictionaryTypeStopPhrase)
	if err != nil {
		return fmt.Errorf("can't migrate stop words, %w", err)
	}
	if s.TotalStopPhrases > 0 {
		log.Printf("[INFO] stop words loaded: %s", s)
	}

	// migrate excluded tokens if files exist
	excludeTokensFile := filepath.Join(settings.Files.SamplesDataPath, excludeTokensFile)
	s, err = migrateDict(excludeTokensFile, storage.DictionaryTypeIgnoredWord)
	if err != nil {
		return fmt.Errorf("can't migrate excluded tokens, %w", err)
	}
	if s.TotalIgnoredWords > 0 {
		log.Printf("[INFO] excluded tokens loaded: %s", s)
	}

	if s.TotalIgnoredWords > 0 || s.TotalStopPhrases > 0 {
		log.Printf("[DEBUG] dictionaries migration done: %s", s)
	}
	return nil
}

// dictReplay reports whether a dictionary file is a byte-identical copy of its *.loaded file.
// importing such a copy would only wipe the edits made since the last import; the updater's rsync
// restores one beside its *.loaded file after every samples repo change.
// an empty dictionary of that type is never a replay, so a new database is still seeded.
func dictReplay(ctx context.Context, dictDB *storage.Dictionary, file string, dictType storage.DictionaryType) (bool, error) {
	loaded, err := os.ReadFile(file + ".loaded") //nolint:gosec // file path is controlled by the app
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("can't read loaded dictionary file, %w", err)
	}
	current, err := os.ReadFile(file) //nolint:gosec // file path is controlled by the app
	if err != nil {
		return false, fmt.Errorf("can't read dictionary file, %w", err)
	}
	if !bytes.Equal(current, loaded) {
		return false, nil
	}
	stats, err := dictDB.Stats(ctx)
	if err != nil {
		return false, fmt.Errorf("can't get dictionary stats, %w", err)
	}
	if dictType == storage.DictionaryTypeStopPhrase {
		return stats.TotalStopPhrases > 0, nil
	}
	return stats.TotalIgnoredWords > 0, nil
}

// backupDB creates a backup of the db file if the version has changed. It copies the db file to a new db file
// named as the original file with a version suffix, e.g., tg-spam.db.master-77e0bfd-20250107T23:17:34.
// The file is created only if the version has changed and a backup file with the name tg-spam.db.<version> does not exist.
// It keeps up to maxBackups files; if maxBackups is 0, no backups are made.
// Files are removed based on the final part of the version, i.e., 20250107T23:17:34, with the oldest backups removed first.
// If the backup file extension suffix with the timestamp is not found, the modification time of the file is used instead.
func backupDB(dbFile, version string, maxBackups int) error {
	if maxBackups == 0 {
		return nil
	}
	backupFile := dbFile + "." + strings.ReplaceAll(version, ".", "_") // replace dots with underscores for file name
	if _, err := os.Stat(backupFile); err == nil {
		// backup file for the version already exists, no need to make it again
		return nil
	}
	if _, err := os.Stat(dbFile); err != nil {
		// db file not found, no need to backup. This is legit if the db is not created yet on the first run
		log.Printf("[WARN] db file not found: %s, skip backup", dbFile)
		return nil
	}

	log.Printf("[DEBUG] db backup: %s -> %s", dbFile, backupFile)
	// copy current db to the backup file
	if err := fileutils.CopyFile(dbFile, backupFile); err != nil {
		return fmt.Errorf("failed to copy db file: %w", err)
	}
	log.Printf("[INFO] db backup created: %s", backupFile)

	// cleanup old backups if needed
	files, err := filepath.Glob(dbFile + ".*")
	if err != nil {
		return fmt.Errorf("failed to list backup files: %w", err)
	}

	if len(files) <= maxBackups {
		return nil
	}

	// sort files by timestamp in version suffix or mod time if suffix not formatted as timestamp
	sort.Slice(files, func(i, j int) bool {
		getTime := func(f string) time.Time {
			base := filepath.Base(f) // file name like this: tg-spam.db.master-77e0bfd-20250107T23:17:34
			// try to get timestamp from version suffix first
			parts := strings.Split(base, "-")
			if len(parts) >= 3 {
				suffix := parts[len(parts)-1]
				if t, err := time.ParseInLocation("20060102T15:04:05", suffix, time.Local); err == nil {
					return t
				}
			}
			// fallback to modification time for non-versioned files
			fi, err := os.Stat(f)
			if err != nil {
				log.Printf("[WARN] can't stat file %s: %v", f, err)
				return time.Now().Local() // treat errored files as newest to avoid deleting them
			}
			return fi.ModTime().Local() // convert to local for consistent comparison
		}
		return getTime(files[i]).Before(getTime(files[j]))
	})

	// remove oldest files
	for i := 0; i < len(files)-maxBackups; i++ {
		if err := os.Remove(files[i]); err != nil {
			return fmt.Errorf("failed to remove old backup %s: %w", files[i], err)
		}
		log.Printf("[DEBUG] db backup removed: %s", files[i])
	}
	return nil
}

// generateAuthHash creates a bcrypt hash from the given password
// If the password is "auto", generates a random password first
func generateAuthHash(password string) (string, error) {
	var hashSource string
	var randomPassword string
	var err error

	// generate random password if needed
	if password == "auto" {
		randomPassword, err = webapi.GenerateRandomPassword(20)
		if err != nil {
			return "", fmt.Errorf("can't generate random password: %w", err)
		}
		hashSource = randomPassword
	} else {
		hashSource = password
	}

	// generate hash from the password or random password
	hash, err := rest.GenerateBcryptHash(hashSource)
	if err != nil {
		return "", fmt.Errorf("can't generate bcrypt hash: %w", err)
	}

	// log the appropriate message
	if password == "auto" {
		log.Printf("[WARN] generated basic auth password for user tg-spam: %q, bcrypt hash: %s", randomPassword, hash)
	} else {
		log.Printf("[INFO] generated bcrypt hash from provided password")
	}

	return hash, nil
}

func setupLog(dbg bool, secrets ...string) {
	logOpts := []lgr.Option{lgr.Msec, lgr.LevelBraces, lgr.StackTraceOnError}
	if dbg {
		logOpts = []lgr.Option{lgr.Debug, lgr.CallerFile, lgr.CallerFunc, lgr.Msec, lgr.LevelBraces, lgr.StackTraceOnError}
	}

	colorizer := lgr.Mapper{
		ErrorFunc:  func(s string) string { return color.New(color.FgHiRed).Sprint(s) },
		WarnFunc:   func(s string) string { return color.New(color.FgRed).Sprint(s) },
		InfoFunc:   func(s string) string { return color.New(color.FgYellow).Sprint(s) },
		DebugFunc:  func(s string) string { return color.New(color.FgWhite).Sprint(s) },
		CallerFunc: func(s string) string { return color.New(color.FgBlue).Sprint(s) },
		TimeFunc:   func(s string) string { return color.New(color.FgCyan).Sprint(s) },
	}
	logOpts = append(logOpts, lgr.Map(colorizer))

	if len(secrets) > 0 {
		logOpts = append(logOpts, lgr.Secret(secrets...))
	}
	lgr.SetupStdLogger(logOpts...)
	lgr.Setup(logOpts...)
}
