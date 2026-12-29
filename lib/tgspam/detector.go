package tgspam

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"log"
	"math"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/forPelevin/gomoji"
	"github.com/go-pkgz/repeater"
	"github.com/go-pkgz/repeater/strategy"

	"github.com/umputun/tg-spam/lib/approved"
	"github.com/umputun/tg-spam/lib/spamcheck"
	"github.com/umputun/tg-spam/lib/tgspam/plugin"
)

//go:generate moq --out mocks/sample_updater.go --pkg mocks --skip-ensure --with-resets . SampleUpdater
//go:generate moq --out mocks/http_client.go --pkg mocks --skip-ensure --with-resets . HTTPClient
//go:generate moq --out mocks/user_storage.go --pkg mocks --skip-ensure --with-resets . UserStorage
//go:generate moq --out mocks/message_counter.go --pkg mocks --skip-ensure --with-resets . MessageCounter
//go:generate moq --out mocks/lua_plugin_engine.go --pkg mocks --skip-ensure --with-resets . LuaPluginEngine

// Detector is a spam detector, thread-safe.
// It uses a set of checks to determine if a message is spam, and also keeps a list of approved users.
type Detector struct {
	Config
	classifier        classifier
	openaiChecker     *openAIChecker
	geminiChecker     *geminiChecker
	jevChecker        *jevChecker
	duplicateDetector *duplicateDetector
	reactionDetector  *reactionDetector
	metaChecks        []MetaCheck
	luaChecks         []plugin.ResultCheck // separate field for Lua plugin checks
	luaJoinChecks     []plugin.JoinCheck   // optional Lua check_join functions, run by CheckJoin
	samples           map[spamClass][]sample
	approvedUsers     map[string]approved.UserInfo
	stopWords         []string
	excludedTokens    map[string]struct{}
	luaEngine         LuaPluginEngine

	spamSamplesUpd SampleUpdater
	hamSamplesUpd  SampleUpdater
	userStorage    UserStorage
	messageCounter MessageCounter

	// history of recent messages to keep in memory
	// can be passed to checkers supporting history
	hamHistory  *spamcheck.LastRequests
	spamHistory *spamcheck.LastRequests

	lock sync.RWMutex
	// auLock guards approvedUsers map access. it is a leaf lock: safe to take while holding
	// d.lock in either mode, never acquire d.lock while holding it. needed because Check
	// updates the map while holding d.lock as a read lock only.
	auLock sync.RWMutex
}

// LLMConsensusMode controls how eligible LLM checks flip the base decision.
type LLMConsensusMode string

const (
	// LLMConsensusAny flips the base decision if any eligible LLM agrees.
	LLMConsensusAny LLMConsensusMode = "any"
	// LLMConsensusAll flips the base decision only if all eligible LLMs agree.
	LLMConsensusAll LLMConsensusMode = "all"
)

// detectorLLMCheck describes how a single LLM provider participates in Detector.Check.
type detectorLLMCheck struct {
	name    string // provider name used in logs
	enabled bool   // whether this provider is configured
	// whether short messages should still be sent to the provider
	checkShortMessages bool
	// whether the provider confirms spam instead of checking clean messages
	veto bool
	// number of recent ham messages to pass as context
	historySize int
	check       func(context.Context, string, []spamcheck.Request) (bool, spamcheck.Response) // provider check function
}

// llmCheckInput groups the per-message state passed to collectLLMCheck.
type llmCheckInput struct {
	req            spamcheck.Request    // original request, used for logging
	cleanMsg       string               // sanitized message text to check
	checks         []spamcheck.Response // accumulated check results so far
	baseSpam       bool                 // base spam decision before LLM
	isShortMessage bool                 // whether the message is below min length
}

type detectorLLMResult struct {
	details spamcheck.Response
	flip    bool
}

// Config is a set of parameters for Detector.
type Config struct {
	SimilarityThreshold float64          // threshold for spam similarity, 0.0 - 1.0
	MinMsgLen           int              // minimum message length to check
	MaxShortMsgCount    int              // ban unapproved user after N short messages without graduation (0 disables)
	MaxAllowedEmoji     int              // maximum number of emojis allowed in a message
	CasAPI              string           // CAS API URL
	CasToken            string           // CAS API token (Combot API key), CAS check is skipped if empty
	CasUserAgent        string           // CAS API User-Agent header value, set only if non-empty
	FirstMessageOnly    bool             // if true, only the first message from a user is checked
	FirstMessagesCount  int              // number of first messages to check for spam
	HTTPClient          HTTPClient       // http client to use for requests
	MinSpamProbability  float64          // minimum spam probability to consider a message spam with classifier, if 0 - ignored
	OpenAIVeto          bool             // if true, openai vetos spam, otherwise vetos ham
	OpenAIHistorySize   int              // history size for openai
	GeminiVeto          bool             // if true, gemini vetos spam, otherwise vetos ham
	GeminiHistorySize   int              // history size for gemini
	JevVeto             bool             // if true, jev vetos spam, otherwise vetos ham
	JevHistorySize      int              // history size for jev
	LLMConsensus        LLMConsensusMode // how eligible LLM checks flip the base decision
	LLMRequestTimeout   time.Duration    // timeout for individual LLM requests, if not set - 30s default
	MultiLangWords      int              // if true, check for number of multi-lingual words
	StorageTimeout      time.Duration    // timeout for storage operations, if not set - no timeout

	// ProhibitedScripts maps a unicode.Scripts name to its range table; a message with
	// ProhibitedLangsMin or more letters in any of these scripts is flagged as spam. an
	// empty map disables the check.
	ProhibitedScripts map[string]*unicode.RangeTable
	// ProhibitedLangsMin is the minimum count of prohibited-script letters that flags a message.
	ProhibitedLangsMin int

	LuaPlugins struct {
		Enabled        bool     // if true, enable Lua plugins
		PluginsDir     string   // directory with Lua plugins
		EnabledPlugins []string // list of enabled plugins (by name, without .lua extension)
		DynamicReload  bool     // if true, enable dynamic reloading of Lua plugins when files change
	}

	AbnormalSpacing struct {
		Enabled                 bool    // if true, enable check for abnormal spacing
		MinWordsCount           int     // the minimum number of words in the message to be considered
		ShortWordLen            int     // the length of the word to be considered short (in rune characters)
		ShortWordRatioThreshold float64 // the ratio of short words to all words in the message
		SpaceRatioThreshold     float64 // the ratio of spaces to all characters in the message
	}

	DuplicateDetection struct {
		Threshold int           // number of duplicate messages to trigger spam (0=disabled)
		Window    time.Duration // time window for duplicate detection
	}

	ReactionSpam struct {
		MaxReactions int           // max reactions per user in window to trigger spam ban (0=disabled)
		Window       time.Duration // time window for reaction spam detection
	}

	HistorySize int // history of recent messages to keep in memory
}

type sample struct {
	text   string         // text as the storage has it, identifies the sample
	tokens map[string]int // words with their counts for the similarity check, set for spam only
}

// SampleUpdater is an interface for updating spam/ham samples on the fly.
type SampleUpdater interface {
	Append(msg string) error        // append a message to the samples storage, replaces the same text of any class
	Remove(msg string) error        // remove a message from the samples storage
	Reader() (io.ReadCloser, error) // return a reader for the samples storage
}

// UserStorage is an interface for approved users storage.
type UserStorage interface {
	Read(ctx context.Context) ([]approved.UserInfo, error) // read approved users from storage
	Write(ctx context.Context, au approved.UserInfo) error // write approved user to storage
	Delete(ctx context.Context, id string) error           // delete approved user from storage
}

// MessageCounter is an interface for per-user message counts and IDs used by the
// short-message flood check. Implemented by *storage.Locator.
type MessageCounter interface {
	CountUserMessages(ctx context.Context, userID string) (int, error)
	UserMessageIDs(ctx context.Context, userID string, limit int) ([]int, error)
}

// HTTPClient is an interface for http client, satisfied by http.Client.
type HTTPClient interface {
	Do(req *http.Request) (*http.Response, error)
}

// LuaPluginEngine defines an interface for the Lua plugin system
type LuaPluginEngine interface {
	LoadScript(path string) error               // loads a single Lua script
	ReloadScript(path string) error             // reloads a single Lua script
	LoadDirectory(dir string) error             // loads all Lua scripts from a directory
	GetCheck(name string) (plugin.Check, error) // returns a specific named plugin check
	GetAllChecks() map[string]plugin.Check      // returns all loaded plugin checks
	Close()                                     // cleans up resources
}

type luaResultEngine interface {
	GetResultCheck(name string) (plugin.ResultCheck, error)
	GetAllResultChecks() map[string]plugin.ResultCheck
}

type luaJoinEngine interface {
	GetJoinCheck(name string) (plugin.JoinCheck, error)
	GetAllJoinChecks() map[string]plugin.JoinCheck
}

// LoadResult is a result of loading samples.
type LoadResult struct {
	ExcludedTokens int // number of excluded tokens
	SpamSamples    int // number of spam samples
	HamSamples     int // number of ham samples
	StopWords      int // number of stop words (phrases)
}

// NewDetector makes a new Detector with the given config.
func NewDetector(p Config) *Detector {
	res := &Detector{
		Config:            p,
		classifier:        newClassifier(),
		approvedUsers:     make(map[string]approved.UserInfo),
		samples:           map[spamClass][]sample{},
		metaChecks:        []MetaCheck{},
		luaChecks:         []plugin.ResultCheck{},
		hamHistory:        spamcheck.NewLastRequests(p.HistorySize),
		spamHistory:       spamcheck.NewLastRequests(p.HistorySize),
		duplicateDetector: newDuplicateDetector(p.DuplicateDetection.Threshold, p.DuplicateDetection.Window),
		reactionDetector:  newReactionDetector(p.ReactionSpam.MaxReactions, p.ReactionSpam.Window),
		luaEngine:         nil, // will be set with WithLuaEngine if needed
	}
	res.LLMConsensus = res.normalizeLLMConsensusMode(p.LLMConsensus)
	// if FirstMessagesCount is set, FirstMessageOnly enforced to true.
	// this is to avoid confusion when FirstMessagesCount is set but FirstMessageOnly is false.
	// the reason for the redundant FirstMessageOnly flag is to avoid breaking api compatibility.
	if p.FirstMessagesCount > 0 {
		res.FirstMessageOnly = true
	}
	if p.FirstMessageOnly && p.FirstMessagesCount == 0 {
		res.FirstMessagesCount = 1 // default value for FirstMessagesCount if FirstMessageOnly is set
	}
	return res
}

// Check checks if a given message is spam. Returns true if spam and also returns a list of check results.
func (d *Detector) Check(req spamcheck.Request) (spam bool, cr []spamcheck.Response) {

	isSpamDetected := func(cr []spamcheck.Response) bool {
		for _, r := range cr {
			if r.Spam {
				return true
			}
		}
		return false
	}

	cleanMsg := d.cleanText(req.Msg)
	d.lock.RLock()
	defer d.lock.RUnlock()

	// check for duplicate messages FIRST - behavioral check that applies to all users
	if d.duplicateDetector != nil {
		cr = append(cr, d.duplicateDetector.check(req))
	}

	// approved user don't need content analysis checks, but only skip if no spam detected by behavioral checks
	if req.UserID != "" && d.FirstMessageOnly && !isSpamDetected(cr) && d.approvedCount(req.UserID) >= d.FirstMessagesCount {
		// include previous check results (e.g., duplicate check) in the response
		return false, append(cr, spamcheck.Response{Name: "pre-approved", Spam: false, Details: "user already approved"})
	}

	// short-message flood: ban unapproved users posting too many short messages.
	// LLM consensus is intentionally bypassed: this is a behavioral signal that does
	// not depend on content, and an LLM looking at the latest single short message
	// has no information that would justify overriding the count.
	if d.MaxShortMsgCount > 0 && d.messageCounter != nil && (d.FirstMessageOnly || d.FirstMessagesCount > 0) {
		if resp := d.isShortMsgFlood(req); resp.Spam {
			cr = append(cr, resp)
			d.spamHistory.Push(req)
			return true, cr
		}
	}

	// prohibited-language: hard block on configured foreign scripts. bypasses the LLM
	// (policy rule the LLM can't override), mirroring the short-msg-flood block above.
	// scans req.AuthoredText() (the user's own text) rather than req.Msg so quoted
	// content the user did not write can't drive an unvetoable permanent ban;
	// the softer content checks below still see the full concatenated req.Msg.
	// ProhibitedLangsMin==0 is treated as disabled: without it a direct library consumer
	// that sets ProhibitedScripts but leaves the min at its zero value would flag every
	// single foreign letter (counts[s]++ -> 1 >= 0).
	if len(d.ProhibitedScripts) > 0 && d.ProhibitedLangsMin > 0 {
		if resp := d.isProhibitedLang(req.AuthoredText()); resp.Spam {
			cr = append(cr, resp)
			d.spamHistory.Push(req)
			return true, cr
		}
	}

	// all the remaining checks are performed sequentially, so we can collect all the results
	luaApprovers := make([]string, 0)

	// check for stop words if any stop words are loaded
	if len(d.stopWords) > 0 {
		cr = append(cr, d.isStopWord(cleanMsg, req))
	}

	// check for emojis if max allowed emojis is set
	if d.MaxAllowedEmoji >= 0 {
		cr = append(cr, d.isManyEmojis(req.Msg))
	}

	// check for spam with meta-checks
	for _, mc := range d.metaChecks {
		cr = append(cr, mc(req))
	}

	// check for spam with Lua plugin checks
	for _, lc := range d.luaChecks {
		result := lc(req)
		cr = append(cr, result.Response)
		if result.Approved && !result.Response.Spam && result.Response.Error == nil && result.Response.Name != "" {
			luaApprovers = append(luaApprovers, result.Response.Name)
		}
	}

	if d.CasAPI != "" && d.CasToken != "" {
		cr = append(cr, d.isCasSpam(req.UserID))
	}

	if d.MultiLangWords > 0 {
		cr = append(cr, d.isMultiLang(req.Msg))
	}

	if d.AbnormalSpacing.Enabled {
		cr = append(cr, d.isAbnormalSpacing(req.Msg))
	}

	// check for message length exceed the minimum size, if min message length is set.
	// the check is done after first simple checks, because stop words and emojis can be triggered by short messages as well.
	isShortMessage := false
	if len([]rune(req.Msg)) < d.MinMsgLen {
		isShortMessage = true
		cr = append(cr, spamcheck.Response{Name: "message length", Spam: false, Details: "too short"})
		// only return early if:
		// 1. we already detected spam from simple checks above, OR
		// 2. no LLM checker is configured for short messages, OR
		// 3. LLM checkers are configured but LLMs won't run (FirstMessageOnly/FirstMessagesCount not set), OR
		// 4. no text is left after cleaning, so LLMs would get an empty request or judge the sender on history alone
		openaiChecksShort := d.openaiChecker != nil && d.openaiChecker.params.CheckShortMessagesWithOpenAI
		geminiChecksShort := d.geminiChecker != nil && d.geminiChecker.params.CheckShortMessages
		jevChecksShort := d.jevChecker != nil && d.jevChecker.params.CheckShortMessages
		llmEligible := d.FirstMessageOnly || d.FirstMessagesCount > 0
		softSpam := isSpamDetected(cr)
		noText := strings.TrimSpace(cleanMsg) == ""
		if softSpam || !llmEligible || noText || (!openaiChecksShort && !geminiChecksShort && !jevChecksShort) {
			if softSpam {
				if approval, ok := luaApprovalResponse(luaApprovers); ok {
					return false, append(cr, approval)
				}
				d.spamHistory.Push(req)
				return true, cr // spam from the checks above
			}
			// don't add short messages to hamHistory as they haven't been properly checked
			return false, cr
		}
		// if we get here, we have a short message but an eligible LLM should still check it
	}

	// check for spam similarity if a similarity threshold is set and spam samples are loaded
	// skip for short messages as similarity doesn't work well on short text
	if !isShortMessage && d.SimilarityThreshold > 0 && len(d.samples[ClassSpam]) > 0 {
		cr = append(cr, d.isSpamSimilarityHigh(cleanMsg))
	}

	// check for spam with classifier if classifier is loaded
	// skip for short messages as classifier doesn't work well on short text
	classifierReady := d.classifier.nAllDocument > 0 &&
		d.classifier.nDocumentByClass["ham"] > 0 && d.classifier.nDocumentByClass["spam"] > 0
	if !isShortMessage && classifierReady {
		cr = append(cr, d.isSpamClassified(cleanMsg))
	}

	baseSpam := isSpamDetected(cr)
	spamDetected := baseSpam
	luaApproved := false
	if baseSpam {
		if approval, ok := luaApprovalResponse(luaApprovers); ok {
			cr = append(cr, approval)
			spamDetected = false
			luaApproved = true
		}
	}

	// we hit eligible LLMs in three cases:
	//  - short message with short-message checking enabled (ignores veto mode since there's no decision to veto)
	//  - all checks passed (ham) and veto is false - improves false negative rate
	//  - checks failed (spam) and veto is true - improves false positive rate
	// FirstMessageOnly or FirstMessagesCount has to be set to use LLMs, because they are slow and expensive to run on all messages
	if !luaApproved && (d.FirstMessageOnly || d.FirstMessagesCount > 0) {
		llmResults := make([]detectorLLMResult, 0, 3)
		llmChecks := []detectorLLMCheck{
			{
				name:               "openai",
				enabled:            d.openaiChecker != nil,
				checkShortMessages: d.openaiChecker != nil && d.openaiChecker.params.CheckShortMessagesWithOpenAI,
				veto:               d.OpenAIVeto,
				historySize:        d.OpenAIHistorySize,
				check: func(ctx context.Context, msg string, history []spamcheck.Request) (bool, spamcheck.Response) {
					return d.openaiChecker.check(ctx, msg, history)
				},
			},
			{
				name:               "gemini",
				enabled:            d.geminiChecker != nil,
				checkShortMessages: d.geminiChecker != nil && d.geminiChecker.params.CheckShortMessages,
				veto:               d.GeminiVeto,
				historySize:        d.GeminiHistorySize,
				check: func(ctx context.Context, msg string, history []spamcheck.Request) (bool, spamcheck.Response) {
					return d.geminiChecker.check(ctx, msg, history)
				},
			},
			{
				name:               "jev",
				enabled:            d.jevChecker != nil,
				checkShortMessages: d.jevChecker != nil && d.jevChecker.params.CheckShortMessages,
				veto:               d.JevVeto,
				historySize:        d.JevHistorySize,
				check: func(ctx context.Context, msg string, history []spamcheck.Request) (bool, spamcheck.Response) {
					return d.jevChecker.check(ctx, msg, history, req.Quote == "")
				},
			},
		}

		inp := llmCheckInput{req: req, cleanMsg: cleanMsg, checks: cr, baseSpam: baseSpam, isShortMessage: isShortMessage}
		for _, llmCheck := range llmChecks {
			if res, ok := d.collectLLMCheck(inp, llmCheck); ok {
				cr = append(cr, res.details)
				inp.checks = cr
				llmResults = append(llmResults, res)
			}
		}

		spamDetected = d.applyLLMConsensus(baseSpam, llmResults, d.LLMConsensus)
	}

	if spamDetected {
		d.spamHistory.Push(req)
		return true, cr
	}

	// update approved users only if it's not paranoid mode and not a check-only request
	// and only if the message was not too short (to ensure we have meaningful content)
	if (d.FirstMessageOnly || d.FirstMessagesCount > 0) && !req.CheckOnly && !isShortMessage {
		ctx, cancel := d.ctxWithStoreTimeout()
		defer cancel()
		d.auLock.Lock()
		// cap the count at the organic approval level: concurrent first messages from the same
		// user can all pass the pre-approved check before any increment lands, and an inflated
		// count would weaken the short-msg-flood excess calculation. sequential flow never gets
		// past FirstMessagesCount because the pre-approved branch short-circuits; the +1 sentinel
		// is reserved for explicit AddApprovedUser and storage-loaded users
		newCount := d.approvedUsers[req.UserID].Count + 1
		if maxCount := max(d.FirstMessagesCount, 1); newCount > maxCount {
			newCount = maxCount
		}
		au := approved.UserInfo{
			Count:     newCount,
			UserID:    req.UserID,
			UserName:  req.UserName,
			Timestamp: time.Now(),
		}
		d.approvedUsers[req.UserID] = au // update approved users status in memory
		d.auLock.Unlock()
		if d.userStorage != nil {
			// update approved users status in storage
			_ = d.userStorage.Write(ctx, au) // ignore error, failed to write to storage is not critical here
		}
	}
	d.hamHistory.Push(req)
	return false, cr
}

func luaApprovalResponse(names []string) (spamcheck.Response, bool) {
	if len(names) == 0 {
		return spamcheck.Response{}, false
	}

	unique := make(map[string]struct{}, len(names))
	for _, name := range names {
		unique[name] = struct{}{}
	}
	uniqueNames := make([]string, 0, len(unique))
	for name := range unique {
		uniqueNames = append(uniqueNames, name)
	}
	sort.Strings(uniqueNames)
	return spamcheck.Response{Name: "lua-approve", Details: "cleared by " + strings.Join(uniqueNames, ", ")}, true
}

func (d *Detector) normalizeLLMConsensusMode(mode LLMConsensusMode) LLMConsensusMode {
	if mode == LLMConsensusAll {
		return mode
	}
	return LLMConsensusAny
}

func (d *Detector) shouldApplyLLMCheck(baseSpam, isShortMessage bool, cfg detectorLLMCheck) bool {
	if isShortMessage {
		return cfg.checkShortMessages
	}
	return (!baseSpam && !cfg.veto) || (baseSpam && cfg.veto)
}

func (d *Detector) collectLLMCheck(inp llmCheckInput, cfg detectorLLMCheck) (detectorLLMResult, bool) {
	if !cfg.enabled || cfg.check == nil {
		return detectorLLMResult{}, false
	}

	if !d.shouldApplyLLMCheck(inp.baseSpam, inp.isShortMessage, cfg) {
		return detectorLLMResult{}, false
	}

	var hist []spamcheck.Request
	if cfg.historySize > 0 && d.HistorySize > 0 {
		hist = d.hamHistory.Last(cfg.historySize)
	}

	ctx, cancel := d.ctxWithLLMTimeout()
	defer cancel()

	spam, details := cfg.check(ctx, inp.cleanMsg, hist)
	if inp.baseSpam && details.Error != nil {
		log.Printf("[WARN] %s error: %v", cfg.name, details.Error)
	}

	log.Printf("[DEBUG] %s result: {%s}", cfg.name, details.String())

	if cfg.veto && !spam && details.Error == nil {
		allChecks := append(append(make([]spamcheck.Response, 0, len(inp.checks)+1), inp.checks...), details)
		log.Printf("[DEBUG] %s vetoed ham message: %q, checks: %s", cfg.name, inp.req.Msg, spamcheck.ChecksToString(allChecks))
	}

	flip := false
	if details.Error == nil {
		flip = (!inp.baseSpam && spam) || (inp.baseSpam && !spam)
	}

	return detectorLLMResult{details: details, flip: flip}, true
}

func (d *Detector) applyLLMConsensus(baseSpam bool, results []detectorLLMResult, mode LLMConsensusMode) bool {
	if len(results) == 0 {
		return baseSpam
	}

	switch d.normalizeLLMConsensusMode(mode) {
	case LLMConsensusAll:
		for _, result := range results {
			if !result.flip {
				return baseSpam
			}
		}
		return !baseSpam
	default:
		for _, result := range results {
			if result.flip {
				return !baseSpam
			}
		}
		return baseSpam
	}
}

// RecordReaction records one net-new reaction for a user and returns spam=true if the reaction threshold is exceeded.
// Callers should invoke this once per added reaction; if a single external event adds multiple reactions, each
// added reaction is counted separately. If the reaction detector is disabled, it returns a non-spam response with
// "disabled" details.
func (d *Detector) RecordReaction(userID int64) spamcheck.Response {
	d.lock.RLock()
	defer d.lock.RUnlock()

	if d.reactionDetector == nil {
		return spamcheck.Response{Name: "reactions", Spam: false, Details: "disabled"}
	}
	return d.reactionDetector.check(userID)
}

// Reset resets spam samples/classifier, excluded tokens, stop words and approved users.
func (d *Detector) Reset() {
	d.lock.Lock()
	defer d.lock.Unlock()

	d.samples = map[spamClass][]sample{}
	d.excludedTokens = map[string]struct{}{}
	d.classifier.reset()
	d.auLock.Lock()
	d.approvedUsers = make(map[string]approved.UserInfo)
	d.auLock.Unlock()
	d.stopWords = []string{}

	// close the Lua engine and reset Lua checks if it exists
	if d.luaEngine != nil {
		d.luaEngine.Close()
		d.luaEngine = nil
		d.luaChecks = nil
		d.luaJoinChecks = nil
	}
}

// WithOpenAIChecker sets an openAIChecker for spam checking.
func (d *Detector) WithOpenAIChecker(client openAIClient, config OpenAIConfig) {
	d.openaiChecker = newOpenAIChecker(client, config)
}

// WithGeminiChecker sets a geminiChecker for spam checking.
// The client's API version is used as is. A genai client for the Gemini Developer API uses v1 by default, set
// HTTPOptions.APIVersion to "v1beta" in its config for models available there only, like gemini-flash-latest.
func (d *Detector) WithGeminiChecker(client geminiClient, config GeminiConfig) {
	d.geminiChecker = newGeminiChecker(client, config)
}

// WithJevChecker sets a jevChecker for spam checking. It returns the constructor's validation
// error and leaves the detector without a jev checker in that case, so a rejected config can
// never be half-applied.
func (d *Detector) WithJevChecker(client HTTPClient, config JevConfig) error {
	checker, err := newJevChecker(client, config)
	if err != nil {
		return fmt.Errorf("failed to create jev checker: %w", err)
	}
	d.jevChecker = checker
	return nil
}

// WithLuaEngine sets a Lua plugin engine and loads plugins. An enabled plugin that isn't loaded is skipped
// with a warning, and the rest are registered.
func (d *Detector) WithLuaEngine(engine LuaPluginEngine) error {
	d.luaEngine = engine

	if !d.LuaPlugins.Enabled || d.LuaPlugins.PluginsDir == "" {
		return nil
	}

	// load all plugins from the directory
	if err := d.luaEngine.LoadDirectory(d.LuaPlugins.PluginsDir); err != nil {
		return fmt.Errorf("failed to load Lua plugins: %w", err)
	}
	resultEngine, supportsResults := engine.(luaResultEngine)

	// register enabled plugins as Lua checks
	if len(d.LuaPlugins.EnabledPlugins) > 0 {
		for _, name := range d.LuaPlugins.EnabledPlugins {
			if supportsResults {
				pluginCheck, err := resultEngine.GetResultCheck(name)
				if err != nil {
					log.Printf("[WARN] skipped Lua plugin %q: %v", name, err)
					continue
				}
				d.luaChecks = append(d.luaChecks, pluginCheck)
				continue
			}

			pluginCheck, err := d.luaEngine.GetCheck(name)
			if err != nil {
				log.Printf("[WARN] skipped Lua plugin %q: %v", name, err)
				continue
			}
			d.luaChecks = append(d.luaChecks, func(req spamcheck.Request) plugin.Result {
				return plugin.Result{Response: pluginCheck(req)}
			})
		}
	} else {
		// if no specific plugins are enabled, load all
		if supportsResults {
			for _, pluginCheck := range resultEngine.GetAllResultChecks() {
				d.luaChecks = append(d.luaChecks, pluginCheck)
			}
		} else {
			for _, pluginCheck := range d.luaEngine.GetAllChecks() {
				check := pluginCheck
				d.luaChecks = append(d.luaChecks, func(req spamcheck.Request) plugin.Result {
					return plugin.Result{Response: check(req)}
				})
			}
		}
	}

	// register join checks from the same plugins, if the engine supports them
	if joinEngine, ok := engine.(luaJoinEngine); ok {
		if len(d.LuaPlugins.EnabledPlugins) > 0 {
			for _, name := range d.LuaPlugins.EnabledPlugins {
				joinCheck, err := joinEngine.GetJoinCheck(name)
				if err != nil {
					log.Printf("[WARN] skipped Lua join check %q: %v", name, err)
					continue
				}
				d.luaJoinChecks = append(d.luaJoinChecks, joinCheck)
			}
		} else {
			for _, joinCheck := range joinEngine.GetAllJoinChecks() {
				d.luaJoinChecks = append(d.luaJoinChecks, joinCheck)
			}
		}
	}

	// set up a watcher for dynamic plugin reloading if enabled
	if d.LuaPlugins.DynamicReload {
		// we need to cast the luaEngine to a *plugin.Checker to access the watcher methods
		checker, ok := d.luaEngine.(*plugin.Checker)
		if !ok {
			log.Printf("[WARN] dynamic Lua plugin reloading enabled but engine doesn't support it")
			return nil
		}

		// create a watcher for the plugins directory
		watcher, err := plugin.NewWatcher(checker, d.LuaPlugins.PluginsDir)
		if err != nil {
			return fmt.Errorf("failed to create watcher for Lua plugins: %w", err)
		}

		// set the watcher on the checker
		checker.SetWatcher(watcher)

		// start the watcher
		if err := watcher.Start(); err != nil {
			return fmt.Errorf("failed to start watcher for Lua plugins: %w", err)
		}
	}

	return nil
}

// WithUserStorage sets a UserStorage for approved users and loads approved users from it.
func (d *Detector) WithUserStorage(storage UserStorage) (count int, err error) {
	d.lock.Lock()
	defer d.lock.Unlock()
	d.auLock.Lock()
	d.approvedUsers = make(map[string]approved.UserInfo) // reset approved users
	d.auLock.Unlock()
	d.userStorage = storage

	ctx, cancel := d.ctxWithStoreTimeout()
	defer cancel()

	users, err := d.userStorage.Read(ctx)
	if err != nil {
		return 0, fmt.Errorf("failed to read approved users from storage: %w", err)
	}
	d.auLock.Lock()
	for _, user := range users {
		user.Count = d.FirstMessagesCount + 1 // +1 to skip first message check if count is 0
		d.approvedUsers[user.UserID] = user
	}
	d.auLock.Unlock()
	return len(users), nil
}

// WithMessageCounter sets a MessageCounter used by the short-message flood check.
func (d *Detector) WithMessageCounter(mc MessageCounter) {
	d.lock.Lock()
	defer d.lock.Unlock()
	d.messageCounter = mc
}

// WithMetaChecks sets a list of meta-checkers.
func (d *Detector) WithMetaChecks(mc ...MetaCheck) {
	d.metaChecks = append(d.metaChecks, mc...)
}

// WithSpamUpdater sets a SampleUpdater for spam samples.
func (d *Detector) WithSpamUpdater(s SampleUpdater) { d.spamSamplesUpd = s }

// WithHamUpdater sets a SampleUpdater for ham samples.
func (d *Detector) WithHamUpdater(s SampleUpdater) { d.hamSamplesUpd = s }

// ApprovedUsers returns a list of approved users.
func (d *Detector) ApprovedUsers() (res []approved.UserInfo) {
	d.lock.RLock()
	defer d.lock.RUnlock()
	d.auLock.RLock()
	res = make([]approved.UserInfo, 0, len(d.approvedUsers))
	for _, info := range d.approvedUsers {
		res = append(res, info)
	}
	d.auLock.RUnlock()
	sort.Slice(res, func(i, j int) bool {
		return res[i].Timestamp.After(res[j].Timestamp)
	})
	return res
}

// approvedCount returns the approved-messages count for a given user ID under auLock.
func (d *Detector) approvedCount(userID string) int {
	d.auLock.RLock()
	defer d.auLock.RUnlock()
	return d.approvedUsers[userID].Count
}

// ForgetMessage removes a message from the duplicate history only, so it stops counting toward the
// duplicates threshold. For a message whose text was edited away and that is not checked anymore.
func (d *Detector) ForgetMessage(userID string, msgID int) {
	d.lock.RLock()
	defer d.lock.RUnlock()

	if d.duplicateDetector == nil {
		return
	}
	id, err := strconv.ParseInt(userID, 10, 64)
	if err != nil {
		return
	}
	d.duplicateDetector.forgetMessage(id, msgID)
}

// IsApprovedUser checks if a given user ID is approved.
// It uses memory cache for approved users and compares the count of messages sent by the user.
func (d *Detector) IsApprovedUser(userID string) bool {
	d.lock.RLock()
	defer d.lock.RUnlock()

	d.auLock.RLock()
	ui, ok := d.approvedUsers[userID]
	d.auLock.RUnlock()
	if !ok {
		return false
	}
	return ui.Count >= d.FirstMessagesCount
}

// AddApprovedUser adds user IDs to the list of approved users.
func (d *Detector) AddApprovedUser(user approved.UserInfo) error {
	d.lock.Lock()
	defer d.lock.Unlock()
	ts := user.Timestamp
	if ts.IsZero() {
		ts = time.Now()
	}
	d.auLock.Lock()
	d.approvedUsers[user.UserID] = approved.UserInfo{
		UserID:    user.UserID,
		UserName:  user.UserName,
		Count:     d.FirstMessagesCount + 1, // +1 to skip first message check if count is 0
		Timestamp: ts,
	}
	d.auLock.Unlock()

	if d.userStorage != nil {
		ctx, cancel := d.ctxWithStoreTimeout()
		defer cancel()
		if err := d.userStorage.Write(ctx, user); err != nil {
			return fmt.Errorf("failed to write approved user %+v to storage: %w", user, err)
		}
	}
	return nil
}

// RemoveApprovedUser removes approved user for given IDs
func (d *Detector) RemoveApprovedUser(id string) error {
	d.lock.Lock()
	d.auLock.Lock()
	delete(d.approvedUsers, id)
	d.auLock.Unlock()
	d.lock.Unlock()

	if d.userStorage != nil {
		ctx, cancel := d.ctxWithStoreTimeout()
		defer cancel()
		if err := d.userStorage.Delete(ctx, id); err != nil {
			return fmt.Errorf("failed to delete approved user %s from storage: %w", id, err)
		}
	}
	return nil
}

// GetLuaPluginNames returns the list of available Lua plugin names.
func (d *Detector) GetLuaPluginNames() []string {
	d.lock.RLock()
	defer d.lock.RUnlock()

	if d.luaEngine == nil || !d.LuaPlugins.Enabled {
		return []string{}
	}

	allChecks := d.luaEngine.GetAllChecks()
	result := make([]string, 0, len(allChecks))

	for name := range allChecks {
		result = append(result, name)
	}

	// sort the result for consistent output
	sort.Strings(result)
	return result
}

// CheckJoin runs the Lua check_join functions for a new chat member. It is spam when at least one
// plugin reports spam without an error. Plugins without check_join give no response. It does not
// touch approved users, history or the LLM checks.
func (d *Detector) CheckJoin(req spamcheck.Request) (spam bool, cr []spamcheck.Response) {
	d.lock.RLock()
	defer d.lock.RUnlock()

	for _, joinCheck := range d.luaJoinChecks {
		resp, ok := joinCheck(req)
		if !ok {
			continue
		}
		cr = append(cr, resp)
		if resp.Spam && resp.Error == nil {
			spam = true
		}
	}
	return spam, cr
}

// LoadSamples loads spam samples from a reader and updates the classifier.
// Reset spam, ham samples/classifier, and excluded tokens.
func (d *Detector) LoadSamples(exclReader io.Reader, spamReaders, hamReaders []io.Reader) (LoadResult, error) {
	d.lock.Lock()
	defer d.lock.Unlock()

	d.samples = map[spamClass][]sample{}
	d.excludedTokens = map[string]struct{}{}
	d.classifier.reset()

	// excluded tokens should be loaded before spam samples to exclude them from spam tokenization
	for t := range d.readerIterator(exclReader) {
		d.excludedTokens[strings.ToLower(t)] = struct{}{}
	}
	lr := LoadResult{ExcludedTokens: len(d.excludedTokens)}

	for line := range d.lines(spamReaders...) {
		lr.SpamSamples += d.addSample(line, ClassSpam)
	}
	for line := range d.lines(hamReaders...) {
		lr.HamSamples += d.addSample(line, ClassHam)
	}
	return lr, nil
}

// LoadStopWords loads stop words from a reader. Reset stop words list before loading.
func (d *Detector) LoadStopWords(readers ...io.Reader) (LoadResult, error) {
	d.lock.Lock()
	defer d.lock.Unlock()

	d.stopWords = []string{}
	for t := range d.readerIterator(readers...) {
		d.stopWords = append(d.stopWords, strings.ToLower(t))
	}
	return LoadResult{StopWords: len(d.stopWords)}, nil
}

// UpdateSpam appends a message to the spam samples file and updates the classifier
func (d *Detector) UpdateSpam(msg string) error {
	return d.updateSample(msg, d.spamSamplesUpd, ClassSpam)
}

// UpdateHam appends a message to the ham samples file and updates the classifier
func (d *Detector) UpdateHam(msg string) error {
	return d.updateSample(msg, d.hamSamplesUpd, ClassHam)
}

// RemoveSpam removes a message from the spam samples file, the classifier and the similarity check,
// with an updater set it fails if the exact text is not a known spam sample
func (d *Detector) RemoveSpam(msg string) error {
	return d.removeSample(msg, d.spamSamplesUpd, ClassSpam)
}

// RemoveHam removes a message from the ham samples file and updates the classifier by unlearning,
// with an updater set it fails if the exact text is not a known ham sample
func (d *Detector) RemoveHam(msg string) error {
	return d.removeSample(msg, d.hamSamplesUpd, ClassHam)
}

// updateSample appends a message to the samples store and updates the classifier
// doesn't reset state, update append samples
func (d *Detector) updateSample(msg string, upd SampleUpdater, sc spamClass) error {
	d.lock.Lock()
	defer d.lock.Unlock()

	if upd == nil {
		return nil
	}

	// write to dynamic samples storage
	if err := upd.Append(msg); err != nil {
		return fmt.Errorf("can't update %s samples: %w", sc, err)
	}

	// the storage keeps one record per text, so a known sample is replaced, whatever its class
	if err := d.forgetSample(msg); err != nil {
		return fmt.Errorf("can't replace %s samples: %w", sc, err)
	}
	d.addSample(msg, sc)
	return nil
}

func (d *Detector) removeSample(msg string, upd SampleUpdater, sc spamClass) error {
	d.lock.Lock()
	defer d.lock.Unlock()

	if upd == nil {
		return nil
	}

	// the storage removes by text alone, so without this check it could drop a sample of the other class
	if !slices.ContainsFunc(d.samples[sc], func(s sample) bool { return s.text == msg }) {
		return fmt.Errorf("can't unlearn %s samples: sample not found", sc)
	}
	if err := upd.Remove(msg); err != nil {
		return fmt.Errorf("can't remove %s samples: %w", sc, err)
	}
	if err := d.forgetSample(msg); err != nil {
		return fmt.Errorf("can't unlearn %s samples: %w", sc, err)
	}
	return nil
}

// addSample learns a sample and returns the number of documents learned, 0 for a blank text
func (d *Detector) addSample(text string, sc spamClass) int {
	docs := d.buildDocs(text, sc)
	d.classifier.learn(docs...)
	s := sample{text: text}
	if sc == ClassSpam {
		s.tokens = d.tokenize(text)
	}
	d.samples[sc] = append(d.samples[sc], s)
	return len(docs)
}

func (d *Detector) forgetSample(text string) error {
	for sc, samples := range d.samples {
		for _, s := range samples {
			if s.text != text {
				continue
			}
			if err := d.classifier.unlearn(d.buildDocs(s.text, sc)...); err != nil {
				return err
			}
		}
		d.samples[sc] = slices.DeleteFunc(samples, func(s sample) bool { return s.text == text })
	}
	return nil
}

// buildDocs builds a list of classifier documents from a message
func (d *Detector) buildDocs(msg string, sc spamClass) []document {
	docs := make([]document, 0) //nolint:prealloc // iterator size unknown
	for token := range d.readerIterator(bytes.NewBufferString(msg)) {
		tokenizedSample := d.tokenize(token)
		tokens := make([]string, 0, len(tokenizedSample))
		for token := range tokenizedSample {
			tokens = append(tokens, token)
		}
		docs = append(docs, newDocument(sc, tokens...))
	}
	return docs
}

// readerIterator parses readers and returns an iterator of data elements, each line is an element.
func (d *Detector) readerIterator(readers ...io.Reader) iter.Seq[string] {
	return func(yield func(string) bool) {
		for line := range d.lines(readers...) {
			cleanToken := strings.Trim(line, " \n\r\t")
			if cleanToken != "" && !yield(cleanToken) {
				return
			}
		}
	}
}

// lines returns an iterator of non-empty lines as they are, with the spaces around the text
func (d *Detector) lines(readers ...io.Reader) iter.Seq[string] {
	return func(yield func(string) bool) {
		for _, reader := range readers {
			scanner := bufio.NewScanner(reader)
			// a line over the limit stops the scan and hides all lines after it. the web api accepts
			// samples up to 1 MiB, far above the default limit of 64 KiB
			scanner.Buffer(nil, 2*1024*1024)
			for scanner.Scan() {
				if line := scanner.Text(); line != "" && !yield(line) {
					return
				}
			}

			if err := scanner.Err(); err != nil {
				log.Printf("[WARN] failed to read tokens, error=%v", err)
			}
		}
	}
}

// tokenize takes a string and returns a map where the keys are unique words (tokens)
// and the values are the frequencies of those words in the string.
// exclude tokens representing common words.
func (d *Detector) tokenize(inp string) map[string]int {
	isExcludedToken := func(token string) bool {
		if _, ok := d.excludedTokens[strings.ToLower(token)]; ok {
			return true
		}
		return false
	}

	tokenFrequency := make(map[string]int)
	for token := range strings.FieldsSeq(inp) {
		if isExcludedToken(token) {
			continue
		}
		token = cleanEmoji(token)
		token = strings.Trim(token, ".,!?-:;()#")
		token = strings.ToLower(token)
		if len([]rune(token)) < 3 {
			continue
		}
		tokenFrequency[strings.ToLower(token)]++
	}
	return tokenFrequency
}

// isSpam checks if a given message is similar to any of the known bad messages
func (d *Detector) isSpamSimilarityHigh(msg string) spamcheck.Response {
	// check for spam similarity
	tokenizedMessage := d.tokenize(msg)
	maxSimilarity := 0.0
	for _, spam := range d.samples[ClassSpam] {
		similarity := d.cosineSimilarity(tokenizedMessage, spam.tokens)
		if similarity > maxSimilarity {
			maxSimilarity = similarity
		}
		if similarity >= d.SimilarityThreshold {
			return spamcheck.Response{Spam: true, Name: "similarity",
				Details: fmt.Sprintf("%0.2f/%0.2f", maxSimilarity, d.SimilarityThreshold)}
		}
	}
	return spamcheck.Response{Spam: false, Name: "similarity",
		Details: fmt.Sprintf("%0.2f/%0.2f", maxSimilarity, d.SimilarityThreshold)}
}

// cosineSimilarity calculates the cosine similarity between two token frequency maps.
func (d *Detector) cosineSimilarity(a, b map[string]int) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0.0
	}

	dotProduct := 0      // sum of product of corresponding frequencies
	normA, normB := 0, 0 // square root of sum of squares of frequencies

	for key, val := range a {
		dotProduct += val * b[key]
		normA += val * val
	}
	for _, val := range b {
		normB += val * val
	}

	if normA == 0 || normB == 0 {
		return 0.0
	}

	// cosine similarity formula
	return float64(dotProduct) / (math.Sqrt(float64(normA)) * math.Sqrt(float64(normB)))
}

// errCasAuth marks a CAS response rejecting the token, which ends retries.
var errCasAuth = errors.New("cas token rejected")

// isCasSpam checks if a given user ID is a spammer with CAS API.
func (d *Detector) isCasSpam(msgID string) spamcheck.Response {
	if msgID == "" {
		return spamcheck.Response{Spam: false, Name: "cas", Details: "check disabled"}
	}
	if _, err := strconv.ParseInt(msgID, 10, 64); err != nil {
		return spamcheck.Response{Spam: false, Name: "cas", Details: fmt.Sprintf("invalid user id %q", msgID)}
	}
	reqURL := fmt.Sprintf("%s/check?user_id=%s", d.CasAPI, msgID)
	req, err := http.NewRequest("GET", reqURL, http.NoBody)
	if err != nil {
		return spamcheck.Response{Spam: false, Name: "cas", Details: fmt.Sprintf("failed to make request %s: %v", reqURL, err)}
	}

	// header, not the api_key query parameter: reqURL goes into Details and log lines
	req.Header.Set("Authorization", "Bearer "+d.CasToken)
	if d.CasUserAgent != "" {
		req.Header.Set("User-Agent", d.CasUserAgent)
	}

	var resp *http.Response
	// wrap HTTP call with retry logic: 3 attempts, 500ms initial delay, exponential backoff with jitter
	rptr := repeater.New(&strategy.Backoff{
		Repeats:  3,
		Duration: 500 * time.Millisecond,
		Factor:   2.0,
		Jitter:   true,
	})

	err = rptr.Do(context.Background(), func() error {
		var httpErr error
		resp, httpErr = d.HTTPClient.Do(req)
		if httpErr != nil {
			return fmt.Errorf("http request failed: %w", httpErr) // retry on network errors
		}

		// retry on 5xx server errors
		if resp.StatusCode >= 500 {
			_ = resp.Body.Close() // ignore close error on retry
			return fmt.Errorf("server error: %d", resp.StatusCode)
		}

		// a rejected token is rejected again on every retry
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			_ = resp.Body.Close()
			return fmt.Errorf("unexpected status: %d: %w", resp.StatusCode, errCasAuth)
		}

		// retry on non-200 status
		if resp.StatusCode != http.StatusOK {
			_ = resp.Body.Close()
			return fmt.Errorf("unexpected status: %d", resp.StatusCode)
		}

		// retry on HTML responses (issue #325)
		contentType := resp.Header.Get("Content-Type")
		if contentType != "" && !strings.Contains(contentType, "application/json") {
			_ = resp.Body.Close()
			return fmt.Errorf("unexpected content type: %s", contentType)
		}

		return nil // success - exit retry loop
	}, errCasAuth)

	if err != nil {
		log.Printf("[WARN] CAS API request failed for user %s: %v", msgID, err)
		return spamcheck.Response{Spam: false, Name: "cas", Details: fmt.Sprintf("failed to send request %s: %v", reqURL, err)}
	}
	defer resp.Body.Close()

	respData := struct {
		OK          bool   `json:"ok"` // ok means user is a spammer
		Description string `json:"description"`
	}{}

	if err := json.NewDecoder(resp.Body).Decode(&respData); err != nil {
		log.Printf("[WARN] CAS API response parse error for user %s: %v", msgID, err)
		return spamcheck.Response{Spam: false, Name: "cas", Details: fmt.Sprintf("failed to parse response from %s: %v", reqURL, err)}
	}
	respData.Description = strings.ToLower(respData.Description)
	respData.Description = strings.TrimSuffix(respData.Description, ".")

	if respData.OK {
		// may return empty description on detected spam
		if respData.Description == "" {
			respData.Description = "spam detected"
		}
		return spamcheck.Response{Name: "cas", Spam: true, Details: respData.Description}
	}
	details := respData.Description
	if details == "" {
		details = "not found"
	}
	return spamcheck.Response{Name: "cas", Spam: false, Details: details}
}

// isSpamClassified classify tokens from a document
func (d *Detector) isSpamClassified(msg string) spamcheck.Response {
	tm := d.tokenize(msg)
	if len(tm) == 0 {
		// with no tokens the classifier answers from the number of spam and ham samples alone
		return spamcheck.Response{Name: "classifier", Spam: false, Details: "no words to classify"}
	}
	tokens := make([]string, 0, len(tm))
	for token := range tm {
		tokens = append(tokens, token)
	}
	class, prob, certain := d.classifier.classify(tokens...)
	isSpam := class == ClassSpam && certain && (d.MinSpamProbability == 0 || prob >= d.MinSpamProbability)

	// handle NaN or infinite probability values
	probStr := "0.00"
	if !math.IsNaN(prob) && !math.IsInf(prob, 0) {
		probStr = fmt.Sprintf("%.2f", prob)
	}

	return spamcheck.Response{Name: "classifier", Spam: isSpam,
		Details: fmt.Sprintf("probability of %s: %s%%", class, probStr)}
}

// isShortMsgFlood checks whether an unapproved user has accumulated too many short
// messages without graduating to approved status. Returns Spam=true with ExtraDeleteIDs
// populated for cleanup when the per-user count of non-graduating messages reaches
// MaxShortMsgCount. Returns Spam=false on the count-error fast-bail and on every other
// non-triggering condition: empty UserID, CheckOnly request, message length >= MinMsgLen,
// or user already approved. An ID-fetch error is logged at WARN and produces Spam=true
// with empty ExtraDeleteIDs (the listener still bans and deletes the triggering message).
// Expected to be called from Check while d.lock is held as a read lock.
func (d *Detector) isShortMsgFlood(req spamcheck.Request) spamcheck.Response {
	const name = "short-msg-flood"
	notSpam := func(details string) spamcheck.Response {
		return spamcheck.Response{Name: name, Spam: false, Details: details}
	}

	if req.UserID == "" || req.CheckOnly {
		return notSpam("skipped")
	}
	if len([]rune(req.Msg)) >= d.MinMsgLen {
		return notSpam("message not short")
	}
	approvedCount := d.approvedCount(req.UserID)
	// defensive: in app/main.go FirstMessageOnly is forced true whenever FirstMessagesCount > 0,
	// so approved users short-circuit at the pre-approved branch in Check and never reach this.
	// the guard matters for library consumers that construct Detector with FirstMessageOnly=false
	// and FirstMessagesCount > 0, where approved users would otherwise fall through to here.
	if approvedCount >= d.FirstMessagesCount {
		return notSpam("user already approved")
	}

	ctx, cancel := d.ctxWithStoreTimeout()
	defer cancel()
	total, err := d.messageCounter.CountUserMessages(ctx, req.UserID)
	if err != nil {
		log.Printf("[WARN] short-msg-flood: count failed for user %s: %v", req.UserID, err)
		return notSpam("count error")
	}
	excess := total - approvedCount
	if excess < d.MaxShortMsgCount {
		return notSpam(fmt.Sprintf("%d/%d", excess, d.MaxShortMsgCount))
	}

	var extraIDs []int
	ids, err := d.messageCounter.UserMessageIDs(ctx, req.UserID, d.MaxShortMsgCount*2)
	if err != nil {
		log.Printf("[WARN] short-msg-flood: ids fetch failed for user %s: %v", req.UserID, err)
	} else {
		// the locator stored the current message before OnMessage runs, so the
		// returned slice includes the triggering ID; the listener deletes it
		// separately via resp.ReplyTo, and feeding it back through ExtraDeleteIDs
		// would issue a second delete that races against the first.
		extraIDs = make([]int, 0, len(ids))
		for _, id := range ids {
			if id == req.Meta.MessageID {
				continue
			}
			extraIDs = append(extraIDs, id)
		}
	}

	return spamcheck.Response{
		Name:           name,
		Spam:           true,
		Details:        fmt.Sprintf("%d messages without approval (threshold %d)", excess, d.MaxShortMsgCount),
		ExtraDeleteIDs: extraIDs,
	}
}

// isProhibitedLang counts letters that belong to any configured prohibited script and
// flags the message as spam once a single script reaches ProhibitedLangsMin. Only
// unicode.IsLetter runes count; digits, punctuation, emoji and spaces are ignored.
// Details names the script that reached the threshold. Unlike isShortMsgFlood this is a
// pure content check and does NOT bail on req.CheckOnly, so the web /check UI exercises it.
func (d *Detector) isProhibitedLang(msg string) spamcheck.Response {
	const name = "prohibited-language"
	scriptNames := make([]string, 0, len(d.ProhibitedScripts))
	for s := range d.ProhibitedScripts {
		scriptNames = append(scriptNames, s)
	}
	sort.Strings(scriptNames) // deterministic reported name and tie-breaking

	counts := make(map[string]int, len(scriptNames))
	for _, r := range msg {
		if !unicode.IsLetter(r) {
			continue
		}
		for _, s := range scriptNames { // scripts are disjoint, so at most one matches per rune
			if unicode.Is(d.ProhibitedScripts[s], r) {
				counts[s]++
				if counts[s] >= d.ProhibitedLangsMin {
					return spamcheck.Response{Name: name, Spam: true, Details: fmt.Sprintf("%s: %d", s, counts[s])}
				}
				break
			}
		}
	}

	topName, topCount := "", 0
	for _, s := range scriptNames {
		if counts[s] > topCount {
			topName, topCount = s, counts[s]
		}
	}
	details := fmt.Sprintf("%d/%d", topCount, d.ProhibitedLangsMin)
	if topName != "" {
		details = fmt.Sprintf("%s: %d/%d", topName, topCount, d.ProhibitedLangsMin)
	}
	return spamcheck.Response{Name: name, Spam: false, Details: details}
}

// isStopWord checks if a given message or username contains any of the stop words.
// stop words prefixed with "=" require exact match (whole text equals the word),
// otherwise substring match is used.
func (d *Detector) isStopWord(msg string, req spamcheck.Request) spamcheck.Response {
	// check message text
	cleanMsg := normalizeSpaces(cleanEmoji(strings.ToLower(msg)))
	for _, word := range d.stopWords { // stop words are already lowercased
		if matchStopWord(cleanMsg, word) {
			return spamcheck.Response{Name: "stopword", Spam: true, Details: strings.TrimPrefix(word, "=")}
		}
	}

	// check username and user id if they are not empty for stop words
	names := []string{}
	if req.UserName != "" {
		names = append(names, req.UserName)
	}
	if req.UserID != "" {
		names = append(names, req.UserID)
	}
	for _, name := range names {
		normalizedName := normalizeSpaces(strings.ToLower(name))
		for _, word := range d.stopWords {
			if matchStopWord(normalizedName, word) {
				return spamcheck.Response{Name: "stopword", Spam: true, Details: strings.TrimPrefix(word, "=")}
			}
		}
	}

	return spamcheck.Response{Name: "stopword", Spam: false, Details: "not found"}
}

// matchStopWord checks if text matches a stop word.
// if word starts with "=", exact match is required (text must equal word).
// otherwise, substring match is used (text must contain word).
func matchStopWord(text, word string) bool {
	if checkWord, found := strings.CutPrefix(word, "="); found {
		// exact match: text must equal the word (without prefix)
		if checkWord == "" {
			return false // skip invalid "=" only pattern
		}
		normalizedWord := normalizeSpaces(checkWord) // word already lowercased at load time
		return text == normalizedWord
	}
	// substring match
	normalizedWord := normalizeSpaces(word) // word already lowercased at load time
	return strings.Contains(text, normalizedWord)
}

// isManyEmojis checks if a given message contains more than MaxAllowedEmoji emojis.
func (d *Detector) isManyEmojis(msg string) spamcheck.Response {
	count := countEmoji(msg)
	return spamcheck.Response{Name: "emoji", Spam: count > d.MaxAllowedEmoji,
		Details: fmt.Sprintf("%d/%d", count, d.MaxAllowedEmoji)}
}

// isMultiLang checks if a given message contains more than MultiLangWords multi-lingual words.
func (d *Detector) isMultiLang(msg string) spamcheck.Response {
	isMultiLingual := func(word string) bool {
		scripts := make(map[string]bool)
		for _, r := range word {
			if r == 'i' || unicode.IsSpace(r) || unicode.IsNumber(r) { // skip 'i' (common in many langs) and spaces
				continue
			}

			// ascii fast path: avoids scanning the ~170 unicode.Scripts tables for the most
			// common runes. mirrors the slow path exactly: ascii letters are Latin, the rest
			// of ascii belongs to Common, so it falls through to the same Other_Math check
			// (which catches '^') and then to punctuation/symbol handling
			if r < 128 {
				switch {
				case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z'):
					scripts["Latin"] = true
				case unicode.In(r, unicode.Other_Math, unicode.Other_Alphabetic):
					scripts["Mathematical"] = true
				case !unicode.IsPunct(r) && !unicode.IsSymbol(r):
					scripts["Other"] = true
				default:
					continue // punctuation and symbols carry no script
				}
				if len(scripts) > 1 {
					return true
				}
				continue
			}

			scriptFound := false
			for name, table := range unicode.Scripts {
				if unicode.Is(table, r) {
					if name != "Common" && name != "Inherited" {
						scripts[name] = true
						if len(scripts) > 1 {
							return true
						}
						scriptFound = true
					}
					break
				}
			}

			// if no specific script was found, it might be a symbol or punctuation
			if !scriptFound {
				// check for mathematical alphanumeric symbols and letterlike symbols
				if unicode.In(r, unicode.Other_Math, unicode.Other_Alphabetic) ||
					(r >= '\U0001D400' && r <= '\U0001D7FF') || // mathematical Alphanumeric Symbols
					(r >= '\u2100' && r <= '\u214F') { // letterlike Symbols
					scripts["Mathematical"] = true
					if len(scripts) > 1 {
						return true
					}
				} else if !unicode.IsPunct(r) && !unicode.IsSymbol(r) {
					// if it's not punctuation or a symbol, count it as "Other"
					scripts["Other"] = true
					if len(scripts) > 1 {
						return true
					}
				}
			}
		}
		return false
	}

	count := 0
	words := strings.FieldsFunc(msg, func(r rune) bool {
		return unicode.IsSpace(r) || r == '-'
	})
	for _, word := range words {
		if isMultiLingual(word) {
			count++
		}
	}
	if count >= d.MultiLangWords {
		return spamcheck.Response{Name: "multi-lingual", Spam: true, Details: fmt.Sprintf("%d/%d", count, d.MultiLangWords)}
	}
	return spamcheck.Response{Name: "multi-lingual", Spam: false, Details: fmt.Sprintf("%d/%d", count, d.MultiLangWords)}
}

// isAbnormalSpacing detects abnormal spacing patterns used to evade filters
// things like this: "w o r d s p a c i n g some thing he re blah blah"
func (d *Detector) isAbnormalSpacing(msg string) spamcheck.Response {
	text := strings.ToUpper(msg)

	// quick check for empty or very short text
	if len(text) < 10 {
		return spamcheck.Response{
			Name:    "word-spacing",
			Spam:    false,
			Details: "too short",
		}
	}

	words := strings.Fields(text)
	// check for minimum number of words
	if len(words) < d.AbnormalSpacing.MinWordsCount {
		return spamcheck.Response{
			Name:    "word-spacing",
			Spam:    false,
			Details: fmt.Sprintf("too few words (%d)", len(words)),
		}
	}

	// count letters and spaces in original text
	var totalChars, spaces int
	for _, r := range text {
		if unicode.IsLetter(r) {
			totalChars++
		} else if unicode.IsSpace(r) {
			spaces++
		}
	}

	// look for suspicious word lengths and spacing patterns
	shortWords := 0
	if d.AbnormalSpacing.ShortWordLen > 0 { // if ShortWordLen is 0, skip short word detection
		for _, word := range words {
			wordRunes := []rune(word)
			if len(wordRunes) <= d.AbnormalSpacing.ShortWordLen && len(wordRunes) > 0 {
				shortWords++
			}
		}
	}

	// safety check
	if spaces == 0 || totalChars == 0 {
		return spamcheck.Response{
			Name:    "word-spacing",
			Spam:    false,
			Details: "no spaces or letters",
		}
	}

	// calculate ratios
	spaceRatio := float64(spaces) / float64(totalChars)
	shortWordRatio := float64(shortWords) / float64(len(words))
	if shortWordRatio > d.AbnormalSpacing.ShortWordRatioThreshold || spaceRatio > d.AbnormalSpacing.SpaceRatioThreshold {
		return spamcheck.Response{
			Name:    "word-spacing",
			Spam:    true,
			Details: fmt.Sprintf("abnormal (ratio: %.2f, short: %.0f%%)", spaceRatio, shortWordRatio*100),
		}
	}

	return spamcheck.Response{
		Name:    "word-spacing",
		Spam:    false,
		Details: fmt.Sprintf("normal (ratio: %.2f, short: %.0f%%)", spaceRatio, shortWordRatio*100),
	}
}

// cleanText removes control and format characters from a given text
func (d *Detector) cleanText(text string) string {
	var result strings.Builder
	result.Grow(len(text))
	for _, r := range text {
		// skip control and format characters
		if unicode.Is(unicode.Cc, r) || unicode.Is(unicode.Cf, r) {
			continue
		}
		// skip specific ranges of invisible characters
		if (r >= 0x200B && r <= 0x200F) || (r >= 0x2060 && r <= 0x206F) {
			continue
		}
		result.WriteRune(r)
	}
	return result.String()
}

func (d *Detector) ctxWithStoreTimeout() (context.Context, context.CancelFunc) {
	if d.StorageTimeout == 0 {
		return context.Background(), func() {}
	}
	return context.WithTimeout(context.Background(), d.StorageTimeout)
}

const defaultLLMRequestTimeout = 30 * time.Second

func (d *Detector) ctxWithLLMTimeout() (context.Context, context.CancelFunc) {
	timeout := d.LLMRequestTimeout
	if timeout == 0 {
		timeout = defaultLLMRequestTimeout
	}
	return context.WithTimeout(context.Background(), timeout)
}

func cleanEmoji(s string) string {
	return gomoji.RemoveEmojis(s)
}

func countEmoji(s string) int {
	return len(gomoji.CollectAll(s))
}

// normalizeSpaces collapses multiple consecutive spaces into a single space
func normalizeSpaces(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
