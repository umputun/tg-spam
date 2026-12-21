// Package config provides the application settings domain model, a database-backed
// store, and a field-level crypter for sensitive values. It is the single source
// of truth for configuration consumed by the app regardless of whether values
// originate from CLI flags, environment variables, or the database.
package config

import (
	"cmp"
	"fmt"
	"math"
	"reflect"
	"time"

	"github.com/umputun/tg-spam/app/storage"
	"github.com/umputun/tg-spam/lib/tgspam"
)

// Settings represents application configuration independent of source (CLI, DB, etc)
type Settings struct {
	// core settings
	InstanceID string `json:"instance_id" yaml:"instance_id" db:"instance_id"`

	// group settings by domain
	Telegram      TelegramSettings      `json:"telegram" yaml:"telegram" db:"telegram"`
	Admin         AdminSettings         `json:"admin" yaml:"admin" db:"admin"`
	History       HistorySettings       `json:"history" yaml:"history" db:"history"`
	Logger        LoggerSettings        `json:"logger" yaml:"logger" db:"logger"`
	CAS           CASSettings           `json:"cas" yaml:"cas" db:"cas"`
	Meta          MetaSettings          `json:"meta" yaml:"meta" db:"meta"`
	OpenAI        OpenAISettings        `json:"openai" yaml:"openai" db:"openai"`
	Gemini        GeminiSettings        `json:"gemini" yaml:"gemini" db:"gemini"`
	Jev           JevSettings           `json:"jev" yaml:"jev" db:"jev"`
	LLM           LLMSettings           `json:"llm" yaml:"llm" db:"llm"`
	LuaPlugins    LuaPluginsSettings    `json:"lua_plugins" yaml:"lua_plugins" db:"lua_plugins"`
	AbnormalSpace AbnormalSpaceSettings `json:"abnormal_spacing" yaml:"abnormal_spacing" db:"abnormal_spacing"`
	Files         FilesSettings         `json:"files" yaml:"files" db:"files"`
	Message       MessageSettings       `json:"message" yaml:"message" db:"message"`
	Server        ServerSettings        `json:"server" yaml:"server" db:"server"`
	Delete        DeleteSettings        `json:"delete" yaml:"delete" db:"delete"`
	Duplicates    DuplicatesSettings    `json:"duplicates" yaml:"duplicates" db:"duplicates"`
	Reactions     ReactionsSettings     `json:"reactions" yaml:"reactions" db:"reactions"`
	Report        ReportSettings        `json:"report" yaml:"report" db:"report"`
	Warn          WarnSettings          `json:"warn" yaml:"warn" db:"warn"`

	// spam detection settings
	SimilarityThreshold float64 `json:"similarity_threshold" yaml:"similarity_threshold" db:"similarity_threshold"`
	MinMsgLen           int     `json:"min_msg_len" yaml:"min_msg_len" db:"min_msg_len"`
	MaxShortMsgCount    int     `json:"max_short_msg_count" yaml:"max_short_msg_count" db:"max_short_msg_count"`
	MaxEmoji            int     `json:"max_emoji" yaml:"max_emoji" db:"max_emoji"`
	MinSpamProbability  float64 `json:"min_spam_probability" yaml:"min_spam_probability" db:"min_spam_probability"`
	MultiLangWords      int     `json:"multi_lang_words" yaml:"multi_lang_words" db:"multi_lang_words"`
	ProhibitedLangs     string  `json:"prohibited_langs" yaml:"prohibited_langs" db:"prohibited_langs"`
	ProhibitedLangsMin  int     `json:"prohibited_langs_min" yaml:"prohibited_langs_min" db:"prohibited_langs_min"`

	// bot behavior settings
	NoSpamReply         bool `json:"no_spam_reply" yaml:"no_spam_reply" db:"no_spam_reply"`
	SuppressJoinMessage bool `json:"suppress_join_message" yaml:"suppress_join_message" db:"suppress_join_message"`

	// cleanup settings
	AggressiveCleanup      bool `json:"aggressive_cleanup" yaml:"aggressive_cleanup" db:"aggressive_cleanup"`
	AggressiveCleanupLimit int  `json:"aggressive_cleanup_limit" yaml:"aggressive_cleanup_limit" db:"aggressive_cleanup_limit"`

	// detection mode settings
	ParanoidMode       bool `json:"paranoid_mode" yaml:"paranoid_mode" db:"paranoid_mode"`
	FirstMessagesCount int  `json:"first_messages_count" yaml:"first_messages_count" db:"first_messages_count"`

	// operation mode settings
	Training   bool   `json:"training" yaml:"training" db:"training_mode"`
	SoftBan    bool   `json:"soft_ban" yaml:"soft_ban" db:"soft_ban_mode"`
	Convert    string `json:"convert" yaml:"convert" db:"convert_mode"`
	MaxBackups int    `json:"max_backups" yaml:"max_backups" db:"max_backups"`
	Dry        bool   `json:"dry" yaml:"dry" db:"dry_mode"`

	// transient fields that should never be stored
	Transient TransientSettings `json:"-" yaml:"-"`
}

// DefaultTelegramTimeout is the HTTP request deadline for a zero Telegram timeout.
const DefaultTelegramTimeout = 30 * time.Second

// TelegramSettings contains Telegram-specific settings
type TelegramSettings struct {
	Group        string        `json:"group" yaml:"group" db:"telegram_group"`
	IdleDuration time.Duration `json:"idle_duration" yaml:"idle_duration" db:"telegram_idle_duration"`
	Timeout      time.Duration `json:"timeout" yaml:"timeout" db:"telegram_timeout"`
	Token        string        `json:"token" yaml:"token" db:"telegram_token"`
}

// HTTPTimeout returns the configured Telegram request timeout or its default.
func (s TelegramSettings) HTTPTimeout() time.Duration {
	return cmp.Or(s.Timeout, DefaultTelegramTimeout)
}

// AdminSettings contains admin-related settings
type AdminSettings struct {
	AdminGroup              string   `json:"admin_group" yaml:"admin_group" db:"admin_group"`
	DisableAdminSpamForward bool     `json:"disable_admin_spam_forward" yaml:"disable_admin_spam_forward" db:"disable_admin_spam_forward"`
	NoLinks                 bool     `json:"no_links" yaml:"no_links" db:"no_links"`
	TestingIDs              []int64  `json:"testing_ids" yaml:"testing_ids" db:"testing_ids"`
	SuperUsers              []string `json:"super_users" yaml:"super_users" db:"super_users"`
}

// HistorySettings contains history-related settings
type HistorySettings struct {
	Duration time.Duration `json:"duration" yaml:"duration" db:"history_duration"`
	MinSize  int           `json:"min_size" yaml:"min_size" db:"history_min_size"`
	Size     int           `json:"size" yaml:"size" db:"history_size"`
}

// LoggerSettings contains logging-related settings
type LoggerSettings struct {
	Enabled    bool   `json:"enabled" yaml:"enabled" db:"logger_enabled"`
	FileName   string `json:"file_name" yaml:"file_name" db:"logger_file_name"`
	MaxSize    string `json:"max_size" yaml:"max_size" db:"logger_max_size"`
	MaxBackups int    `json:"max_backups" yaml:"max_backups" db:"logger_max_backups"`
}

// CASSettings contains Combot Anti-Spam System settings
type CASSettings struct {
	API       string        `json:"api" yaml:"api" db:"cas_api"`
	Token     string        `json:"token" yaml:"token" db:"cas_token"`
	Timeout   time.Duration `json:"timeout" yaml:"timeout" db:"cas_timeout"`
	UserAgent string        `json:"user_agent" yaml:"user_agent" db:"cas_user_agent"`
}

// MetaSettings contains message metadata check settings
type MetaSettings struct {
	LinksLimit      int    `json:"links_limit" yaml:"links_limit" db:"meta_links_limit"`
	MentionsLimit   int    `json:"mentions_limit" yaml:"mentions_limit" db:"meta_mentions_limit"`
	ImageOnly       bool   `json:"image_only" yaml:"image_only" db:"meta_image_only"`
	ImageTextLen    int    `json:"image_text_len" yaml:"image_text_len" db:"meta_image_text_len"`
	LinksOnly       bool   `json:"links_only" yaml:"links_only" db:"meta_links_only"`
	MentionOnly     bool   `json:"mention_only" yaml:"mention_only" db:"meta_mention_only"`
	VideosOnly      bool   `json:"videos_only" yaml:"videos_only" db:"meta_videos_only"`
	DocumentsOnly   bool   `json:"documents_only" yaml:"documents_only" db:"meta_documents_only"`
	AudiosOnly      bool   `json:"audios_only" yaml:"audios_only" db:"meta_audios_only"`
	Forward         bool   `json:"forward" yaml:"forward" db:"meta_forward"`
	Keyboard        bool   `json:"keyboard" yaml:"keyboard" db:"meta_keyboard"`
	UsernameSymbols string `json:"username_symbols" yaml:"username_symbols" db:"meta_username_symbols"`
	ContactOnly     bool   `json:"contact_only" yaml:"contact_only" db:"meta_contact_only"`
	Giveaway        bool   `json:"giveaway" yaml:"giveaway" db:"meta_giveaway"`
	ExternalReply   bool   `json:"external_reply" yaml:"external_reply" db:"meta_external_reply"`
	Sticker         bool   `json:"sticker" yaml:"sticker" db:"meta_sticker"`
}

// OpenAISettings contains OpenAI integration settings
type OpenAISettings struct {
	APIBase            string   `json:"api_base" yaml:"api_base" db:"openai_api_base"`
	Veto               bool     `json:"veto" yaml:"veto" db:"openai_veto"`
	Prompt             string   `json:"prompt" yaml:"prompt" db:"openai_prompt"`
	CustomPrompts      []string `json:"custom_prompts" yaml:"custom_prompts" db:"openai_custom_prompts"`
	Model              string   `json:"model" yaml:"model" db:"openai_model"`
	Token              string   `json:"token" yaml:"token" db:"openai_token"`
	MaxTokensResponse  int      `json:"max_tokens_response" yaml:"max_tokens_response" db:"openai_max_tokens_response"`
	MaxTokensRequest   int      `json:"max_tokens_request" yaml:"max_tokens_request" db:"openai_max_tokens_request"`
	MaxSymbolsRequest  int      `json:"max_symbols_request" yaml:"max_symbols_request" db:"openai_max_symbols_request"`
	RetryCount         int      `json:"retry_count" yaml:"retry_count" db:"openai_retry_count"`
	HistorySize        int      `json:"history_size" yaml:"history_size" db:"openai_history_size"`
	ReasoningEffort    string   `json:"reasoning_effort" yaml:"reasoning_effort" db:"openai_reasoning_effort"`
	CheckShortMessages bool     `json:"check_short_messages" yaml:"check_short_messages" db:"openai_check_short_messages"`
}

// GeminiSettings contains Gemini LLM integration settings
type GeminiSettings struct {
	Token              string   `json:"token" yaml:"token" db:"gemini_token"`
	Veto               bool     `json:"veto" yaml:"veto" db:"gemini_veto"`
	Prompt             string   `json:"prompt" yaml:"prompt" db:"gemini_prompt"`
	CustomPrompts      []string `json:"custom_prompts" yaml:"custom_prompts" db:"gemini_custom_prompts"`
	Model              string   `json:"model" yaml:"model" db:"gemini_model"`
	MaxTokensResponse  int32    `json:"max_tokens_response" yaml:"max_tokens_response" db:"gemini_max_tokens_response"`
	MaxSymbolsRequest  int      `json:"max_symbols_request" yaml:"max_symbols_request" db:"gemini_max_symbols_request"`
	RetryCount         int      `json:"retry_count" yaml:"retry_count" db:"gemini_retry_count"`
	HistorySize        int      `json:"history_size" yaml:"history_size" db:"gemini_history_size"`
	CheckShortMessages bool     `json:"check_short_messages" yaml:"check_short_messages" db:"gemini_check_short_messages"`
}

// JevSettings contains jev decision-model integration settings
type JevSettings struct {
	Token              string  `json:"token" yaml:"token" db:"jev_token"`
	APIBase            string  `json:"api_base" yaml:"api_base" db:"jev_api_base"`
	Veto               bool    `json:"veto" yaml:"veto" db:"jev_veto"`
	Model              string  `json:"model" yaml:"model" db:"jev_model"`
	Question           string  `json:"question" yaml:"question" db:"jev_question"`
	CriteriaSpam       string  `json:"criteria_spam" yaml:"criteria_spam" db:"jev_criteria_spam"`
	CriteriaHam        string  `json:"criteria_ham" yaml:"criteria_ham" db:"jev_criteria_ham"`
	Threshold          float64 `json:"threshold" yaml:"threshold" db:"jev_threshold"`
	MaxSymbolsRequest  int     `json:"max_symbols_request" yaml:"max_symbols_request" db:"jev_max_symbols_request"`
	RetryCount         int     `json:"retry_count" yaml:"retry_count" db:"jev_retry_count"`
	HistorySize        int     `json:"history_size" yaml:"history_size" db:"jev_history_size"`
	CheckShortMessages bool    `json:"check_short_messages" yaml:"check_short_messages" db:"jev_check_short_messages"`
	GibberishThreshold float64 `json:"gibberish_threshold" yaml:"gibberish_threshold" db:"jev_gibberish_threshold"`
}

// LLMSettings contains shared LLM orchestration settings
type LLMSettings struct {
	Consensus      string        `json:"consensus" yaml:"consensus" db:"llm_consensus"`
	RequestTimeout time.Duration `json:"request_timeout" yaml:"request_timeout" db:"llm_request_timeout"`
}

// DeleteSettings contains settings for automatic deletion of service messages
type DeleteSettings struct {
	JoinMessages  bool `json:"join_messages" yaml:"join_messages" db:"delete_join_messages"`
	LeaveMessages bool `json:"leave_messages" yaml:"leave_messages" db:"delete_leave_messages"`
}

// DuplicatesSettings contains duplicate-message detection settings
type DuplicatesSettings struct {
	Threshold int           `json:"threshold" yaml:"threshold" db:"duplicates_threshold"`
	Window    time.Duration `json:"window" yaml:"window" db:"duplicates_window"`
}

// ReactionsSettings contains reaction-spam detection settings
type ReactionsSettings struct {
	MaxReactions int           `json:"max_reactions" yaml:"max_reactions" db:"reactions_max_reactions"`
	Window       time.Duration `json:"window" yaml:"window" db:"reactions_window"`
}

// ReportSettings contains user-report feature settings
type ReportSettings struct {
	Enabled          bool          `json:"enabled" yaml:"enabled" db:"report_enabled"`
	Threshold        int           `json:"threshold" yaml:"threshold" db:"report_threshold"`
	AutoBanThreshold int           `json:"auto_ban_threshold" yaml:"auto_ban_threshold" db:"report_auto_ban_threshold"`
	RateLimit        int           `json:"rate_limit" yaml:"rate_limit" db:"report_rate_limit"`
	RatePeriod       time.Duration `json:"rate_period" yaml:"rate_period" db:"report_rate_period"`
}

// WarnSettings contains admin /warn auto-ban settings
type WarnSettings struct {
	Threshold int           `json:"threshold" yaml:"threshold" db:"warn_threshold"`
	Window    time.Duration `json:"window" yaml:"window" db:"warn_window"`
}

// LuaPluginsSettings contains Lua plugins settings
type LuaPluginsSettings struct {
	Enabled        bool     `json:"enabled" yaml:"enabled" db:"lua_plugins_enabled"`
	PluginsDir     string   `json:"plugins_dir" yaml:"plugins_dir" db:"lua_plugins_dir"`
	EnabledPlugins []string `json:"enabled_plugins" yaml:"enabled_plugins" db:"lua_enabled_plugins"`
	DynamicReload  bool     `json:"dynamic_reload" yaml:"dynamic_reload" db:"lua_dynamic_reload"`
}

// AbnormalSpaceSettings contains abnormal spacing detection settings
type AbnormalSpaceSettings struct {
	Enabled                 bool    `json:"enabled" yaml:"enabled" db:"abnormal_spacing_enabled"`
	SpaceRatioThreshold     float64 `json:"space_ratio_threshold" yaml:"space_ratio_threshold" db:"abnormal_spacing_ratio"`
	ShortWordRatioThreshold float64 `json:"short_word_ratio_threshold" yaml:"short_word_ratio_threshold" db:"abnormal_spacing_short_ratio"`
	ShortWordLen            int     `json:"short_word_len" yaml:"short_word_len" db:"abnormal_spacing_short_word"`
	MinWords                int     `json:"min_words" yaml:"min_words" db:"abnormal_spacing_min_words"`
}

// FilesSettings contains file location settings
type FilesSettings struct {
	SamplesDataPath string `json:"samples_data_path" yaml:"samples_data_path" db:"files_samples_path"`
	DynamicDataPath string `json:"dynamic_data_path" yaml:"dynamic_data_path" db:"files_dynamic_path"`
	WatchInterval   int    `json:"watch_interval_secs" yaml:"watch_interval_secs" db:"files_watch_interval_secs"`
}

// MessageSettings contains message customization settings
type MessageSettings struct {
	Startup       string `json:"startup" yaml:"startup" db:"message_startup"`
	Spam          string `json:"spam" yaml:"spam" db:"message_spam"`
	Dry           string `json:"dry" yaml:"dry" db:"message_dry"`
	Warn          string `json:"warn" yaml:"warn" db:"message_warn"`
	Unban         string `json:"unban" yaml:"unban" db:"message_unban"`
	UsernameLabel string `json:"username_label" yaml:"username_label" db:"message_username_label"`
}

// ServerSettings contains web server settings
type ServerSettings struct {
	Enabled    bool   `json:"enabled" yaml:"enabled" db:"server_enabled"`
	ListenAddr string `json:"listen_addr" yaml:"listen_addr" db:"server_listen_addr"`
	AuthUser   string `json:"auth_user,omitempty" yaml:"auth_user,omitempty" db:"server_auth_user"`
	AuthHash   string `json:"auth_hash" yaml:"auth_hash" db:"server_auth_hash"`
}

// TransientSettings contains settings that should never be persisted
type TransientSettings struct {
	// connection parameters
	DataBaseURL    string        `json:"-" yaml:"-"`
	StorageTimeout time.Duration `json:"-" yaml:"-"`

	// control flags
	ConfigDB bool `json:"-" yaml:"-"`
	Dbg      bool `json:"-" yaml:"-"`
	TGDbg    bool `json:"-" yaml:"-"`

	// encryption for database stored configuration
	ConfigDBEncryptKey string `json:"-" yaml:"-"`

	// LuaUnrestricted gives Lua plugins every library, os and io included
	LuaUnrestricted bool `json:"-" yaml:"-"`

	// temporary auth password (used only to generate hash)
	WebAuthPasswd string `json:"-" yaml:"-"`

	// authFromCLI marks web auth (hash or password) as held in memory rather
	// than authoritative in the database. It is set by applyCLIOverrides for
	// explicit --server.auth/--server.auth-hash overrides, and by
	// applyAutoAuthFallback for the auto-generated password safety net. When
	// true, loadConfigHandler preserves the in-memory auth state across
	// reloads so the override survives; when false, reload picks up fresh
	// DB values.
	AuthFromCLI bool `json:"-" yaml:"-"`

	// CredentialsFromCLI lists the sensitive fields (Field* names) whose in-memory
	// value was supplied on the command line or through the environment. Such a
	// value belongs to the process, not to the database: Store.Save writes the
	// value already stored in the database for these fields instead, and
	// loadConfigHandler keeps the in-memory value across reloads. Explicit
	// persistence (the save-config command) clears the list first.
	CredentialsFromCLI []string `json:"-" yaml:"-"`
}

// New creates a new settings instance
func New() *Settings {
	return &Settings{}
}

// Validate checks cross-field invariants that must hold regardless of the config
// source (CLI flags, database, or the web UI). It is the single validation entry
// point shared by startup, save-config, and the web save handler, so an invalid
// combination entered anywhere is rejected before it is persisted rather than
// bricking the next --confdb startup.
func (s *Settings) Validate() error {
	if s.IsTelegramEnabled() && s.Telegram.HTTPTimeout() < 2*time.Second {
		return fmt.Errorf("telegram.timeout (%v) must be at least 2s or 0 (uses the default)", s.Telegram.Timeout)
	}
	if s.Report.AutoBanThreshold > 0 && s.Report.AutoBanThreshold < s.Report.Threshold {
		return fmt.Errorf("auto-ban-threshold (%d) must be >= threshold (%d) or 0 (disabled)",
			s.Report.AutoBanThreshold, s.Report.Threshold)
	}
	if s.Warn.Threshold < 0 {
		return fmt.Errorf("warn.threshold (%d) must be >= 0 (0 disables auto-ban)", s.Warn.Threshold)
	}
	if s.Warn.Threshold > 0 && s.Warn.Window <= 0 {
		return fmt.Errorf("warn.threshold (%d) is set but warn.window (%v) is not positive",
			s.Warn.Threshold, s.Warn.Window)
	}
	if s.Warn.Threshold > 0 && s.Warn.Window > storage.WarningsRetention {
		return fmt.Errorf("warn.window (%v) exceeds storage retention (%v); older rows are pruned and would not be counted",
			s.Warn.Window, storage.WarningsRetention)
	}
	if s.MaxShortMsgCount < 0 {
		return fmt.Errorf("max-short-msg-count (%d) must be >= 0 (0 disables)", s.MaxShortMsgCount)
	}
	if s.Meta.ImageTextLen < 0 {
		return fmt.Errorf("meta.image-text-len (%d) must be >= 0 (0 uses min-msg-len)", s.Meta.ImageTextLen)
	}
	// MaxShortMsgCount needs the detector's first-message-only path active. ParanoidMode
	// in makeDetector forces FirstMessageOnly=false and FirstMessagesCount=0 regardless
	// of the configured FirstMessagesCount, which would silently disable this check.
	if s.MaxShortMsgCount > 0 && s.ParanoidMode {
		return fmt.Errorf("max-short-msg-count is incompatible with paranoid mode")
	}
	// isShortMsgFlood skips any message at least MinMsgLen runes long: 0 exempts everything and 1
	// every non-empty message, so short text probes, the pattern the check targets, never count.
	if s.MaxShortMsgCount > 0 && s.MinMsgLen <= 1 {
		return fmt.Errorf("max-short-msg-count requires min-msg-len > 1 (got %d)", s.MinMsgLen)
	}
	// ValidateProhibitedLangs already returns a fully-formed, user-facing message
	// shared across all call sites; return it verbatim.
	if err := tgspam.ValidateProhibitedLangs(s.ProhibitedLangs, s.ProhibitedLangsMin); err != nil {
		return err //nolint:wrapcheck // message is already contextual and shared across call sites
	}
	if err := s.validateJev(); err != nil {
		return err
	}
	return nil
}

// validateJev enforces the same contract newJevChecker does, gated on the same predicate the
// startup wiring uses, so a config accepted here can never fail to construct at next startup.
func (s *Settings) validateJev() error {
	if !s.IsJevEnabled() {
		return nil
	}
	if math.IsNaN(s.Jev.Threshold) || math.IsInf(s.Jev.Threshold, 0) {
		return fmt.Errorf("jev.threshold (%v) must be a finite number", s.Jev.Threshold)
	}
	if s.Jev.Threshold <= 0 || s.Jev.Threshold > 1 {
		return fmt.Errorf("jev.threshold (%v) must be in (0, 1]", s.Jev.Threshold)
	}
	if s.Jev.MaxSymbolsRequest < 0 {
		return fmt.Errorf("jev.max-symbols-request (%d) must be >= 0 (0 uses the default)", s.Jev.MaxSymbolsRequest)
	}
	if s.Jev.Question == "" {
		return fmt.Errorf("jev.question must not be empty")
	}
	if s.Jev.CriteriaSpam == "" {
		return fmt.Errorf("jev.criteria-spam must not be empty")
	}
	if s.Jev.CriteriaHam == "" {
		return fmt.Errorf("jev.criteria-ham must not be empty")
	}
	if math.IsNaN(s.Jev.GibberishThreshold) || math.IsInf(s.Jev.GibberishThreshold, 0) {
		return fmt.Errorf("jev.gibberish-threshold (%v) must be a finite number", s.Jev.GibberishThreshold)
	}
	if s.Jev.GibberishThreshold < 0 || s.Jev.GibberishThreshold > 1 {
		return fmt.Errorf("jev.gibberish-threshold (%v) must be in [0, 1] (0 disables)", s.Jev.GibberishThreshold)
	}
	// history is flattened into the judged message, so an uncaught gibberish post in the ham history would
	// reach every later request; that combination was never evaluated
	if s.Jev.GibberishThreshold > 0 && s.Jev.HistorySize > 0 {
		return fmt.Errorf("jev.gibberish-threshold requires jev.history-size 0, got %d", s.Jev.HistorySize)
	}
	return nil
}

// IsJevEnabled returns true if jev integration is enabled. Token only, unlike IsOpenAIEnabled:
// --jev.apibase carries no default tag, but gating on it would still enable jev for anyone who
// points it at a proxy without a credential.
func (s *Settings) IsJevEnabled() bool {
	return s.Jev.Token != ""
}

// IsOpenAIEnabled returns true if OpenAI integration is enabled
func (s *Settings) IsOpenAIEnabled() bool {
	return s.OpenAI.APIBase != "" || s.OpenAI.Token != ""
}

// IsMetaEnabled returns true if any meta check is enabled
func (s *Settings) IsMetaEnabled() bool {
	return s.Meta.ImageOnly ||
		s.Meta.LinksLimit >= 0 ||
		s.Meta.MentionsLimit >= 0 ||
		s.Meta.LinksOnly ||
		s.Meta.MentionOnly ||
		s.Meta.VideosOnly ||
		s.Meta.DocumentsOnly ||
		s.Meta.AudiosOnly ||
		s.Meta.Forward ||
		s.Meta.Keyboard ||
		s.Meta.UsernameSymbols != "" ||
		s.Meta.ContactOnly ||
		s.Meta.Giveaway ||
		s.Meta.ExternalReply ||
		s.Meta.Sticker
}

// IsCASEnabled returns true if the CAS API URL is set. The check also needs CAS.Token and is
// skipped without it; this reports the configured intent the web form's toggle edits.
func (s *Settings) IsCASEnabled() bool {
	return s.CAS.API != ""
}

// IsStartupMessageEnabled returns true if a startup message is configured
func (s *Settings) IsStartupMessageEnabled() bool {
	return s.Message.Startup != ""
}

// IsTelegramEnabled reports whether startup will create a Telegram client.
func (s *Settings) IsTelegramEnabled() bool {
	return s.Convert != "only" && s.Telegram.Token != "" && s.Telegram.Group != ""
}

// zeroAwarePaths lists Settings field paths where the zero value is a meaningful
// operator choice (typically "disabled" or a special semantic) rather than a
// missing JSON key. ApplyDefaults must NOT overwrite zero on these fields,
// because doing so would silently re-enable a feature the operator intentionally
// disabled by saving zero into the DB blob.
//
// Each entry is documented with the runtime check (file:line) that interprets
// zero as a real value. If a new such check is added, the corresponding field
// path must be added here.
var zeroAwarePaths = map[string]bool{
	// "disabled when zero/negative" semantics
	"Meta.LinksLimit":         true, // app/main.go:799 (>= 0); app/config/settings.go IsMetaEnabled (>= 0)
	"Meta.MentionsLimit":      true, // app/main.go:803 (>= 0); app/config/settings.go IsMetaEnabled (>= 0)
	"MaxEmoji":                true, // lib/tgspam/detector.go:249 (>= 0): -1 disables, 0 = no emojis allowed
	"MultiLangWords":          true, // lib/tgspam/detector.go:268 (> 0): 0 disables
	"MaxBackups":              true, // app/main.go:546 (> 0): description says "set 0 to disable"
	"Reactions.MaxReactions":  true, // app/main.go:724 (> 0): 0 disables
	"Duplicates.Threshold":    true, // app/main.go:717 (> 0): 0 disables
	"Report.AutoBanThreshold": true, // app/main.go:336, app/events/reports.go:191 (> 0): 0 disables
	"Report.RateLimit":        true, // app/events/reports.go:154 (<= 0): 0 disables rate limiting
	"Warn.Threshold":          true, // app/main.go, app/events/admin.go (> 0): 0 disables
	"OpenAI.HistorySize":      true, // lib/tgspam/detector.go:409 (> 0): 0 disables history
	"Gemini.HistorySize":      true, // lib/tgspam/detector.go:409 (> 0): 0 disables history
	"Jev.HistorySize":         true, // lib/tgspam/detector.go:409 (> 0): 0 disables history
	"Jev.GibberishThreshold":  true, // lib/tgspam/jev.go buildRequest (> 0): 0 disables the gibberish question
	"FirstMessagesCount":      true, // app/main.go:703, lib/tgspam/detector.go:205,208 (> 0): 0 disables
	"SimilarityThreshold":     true, // lib/tgspam/detector.go:302 (> 0): 0 disables similarity check
	"MinSpamProbability":      true, // lib/tgspam/detector.go:1014 (== 0): 0 = always classify spam
	"MaxShortMsgCount":        true, // lib/tgspam/detector.go:253 (> 0): 0 disables
	"MinMsgLen":               true, // lib/tgspam/detector.go:348 (<): 0 disables the length gate
	"CAS.API":                 true, // lib/tgspam/detector.go Check (!= ""): empty disables CAS
	"Meta.ImageTextLen":       true, // app/main.go image-only wiring (> 0): 0 falls back to MinMsgLen
	"ProhibitedLangs":         true, // lib/tgspam/detector.go:276 (len > 0): empty disables
	"Message.Unban":           true, // app/events/admin.go:1085 (!= ""): empty disables
}

// ApplyDefaults fills zero-valued fields in s with the corresponding values from
// template. Fields listed in zeroAwarePaths are never overwritten regardless of
// their current value, because zero on those fields is a meaningful operator
// choice rather than missing data.
//
// The Transient group is intentionally skipped — it is fed from CLI options
// elsewhere (optToSettings, applyCLIOverrides) and must not inherit template
// values built from CLI struct tags.
//
// Slice fields with no default tag in the CLI struct (which is currently every
// slice in the options struct) end up as nil in the template, so ApplyDefaults
// will not overwrite an empty slice in the target.
func (s *Settings) ApplyDefaults(template *Settings) {
	if template == nil {
		return
	}
	applyDefaultsRecursive(reflect.ValueOf(s).Elem(), reflect.ValueOf(template).Elem(), "")
}

// applyDefaultsRecursive walks two parallel struct values and fills zero leaf
// fields in target from the corresponding leaf fields in template. Skips the
// Transient group and any field path listed in zeroAwarePaths.
func applyDefaultsRecursive(target, template reflect.Value, path string) {
	if target.Kind() != reflect.Struct {
		return
	}
	tt := target.Type()
	for i := 0; i < target.NumField(); i++ {
		ft := tt.Field(i)
		if !ft.IsExported() {
			continue
		}
		// the Transient group is CLI-fed elsewhere; defaults must not flow into it
		if ft.Name == "Transient" {
			continue
		}
		fieldPath := ft.Name
		if path != "" {
			fieldPath = path + "." + ft.Name
		}
		targetField := target.Field(i)
		templateField := template.Field(i)

		// recurse into nested settings structs (time.Duration is int64-aliased,
		// so its Kind is Int64, not Struct — handled by the leaf branch below)
		if targetField.Kind() == reflect.Struct {
			applyDefaultsRecursive(targetField, templateField, fieldPath)
			continue
		}

		// leaf field: respect zero-aware paths regardless of current value
		if zeroAwarePaths[fieldPath] {
			continue
		}

		if !targetField.CanSet() {
			continue
		}
		if targetField.IsZero() && !templateField.IsZero() {
			targetField.Set(templateField)
		}
	}
}
