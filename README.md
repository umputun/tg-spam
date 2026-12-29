# tg-spam

TG-Spam is an effective, self-hosted anti-spam bot specifically crafted for Telegram groups. Setting it up is straightforward as a Docker container, needing just a Telegram token and a group name or ID for the user to get started. Once activated, TG-Spam oversees messages, leveraging an advanced spam detection methods to pinpoint and eliminate spam content.

<div align="center">
  <img class="logo" src="https://github.com/umputun/tg-spam/raw/master/site/tg-spam-bg.png" width="400px" alt="TG-Spam | Spam Hunter"/>
</div>

<div align="center">

[![build](https://github.com/umputun/tg-spam/actions/workflows/ci.yml/badge.svg)](https://github.com/umputun/tg-spam/actions/workflows/ci.yml)&nbsp;[![Coverage Status](https://coveralls.io/repos/github/umputun/tg-spam/badge.svg?branch=master)](https://coveralls.io/github/umputun/tg-spam?branch=master)&nbsp;[![Go Report Card](https://goreportcard.com/badge/github.com/umputun/tg-spam)](https://goreportcard.com/report/github.com/umputun/tg-spam)&nbsp;[![Docker Hub](https://img.shields.io/docker/automated/jrottenberg/ffmpeg.svg)](https://hub.docker.com/r/umputun/tg-spam)

</div>

## What is it and how it works?

TG-Spam keeps an eye on messages in Telegram groups, looking out for spam. It's quick to act, deleting spammy messages and banning the users who send them. The bot is also smart and gets smarter over time, learning from human guidance to catch new kinds of spam. It's a self-hosted tool that's pretty flexible in how you set it up, working great as a Docker container on anything from a small VPS to a Raspberry Pi. Plus, its Docker image supports various architectures like amd64, arm64, and armv7, and there are also binaries available for Linux, macOS, and Windows.

TG-Spam's spam detection algorithm is multifaceted, incorporating several criteria to ensure high accuracy and efficiency:

- **Message Analysis**: It evaluates messages for similarities to known spam, flagging those that match typical spam characteristics.
- **Integration with Combot Anti-Spam System (CAS)**: It cross-references users with the Combot Anti-Spam System, a reputable external anti-spam database.
- **Spam Message Similarity Check**: TG-Spam assesses the overall resemblance of each message to known spam patterns.
- **Stop Words Comparison**: Messages are compared against a curated list of stop words commonly found in spam.
- **OpenAI Integration**: TG-Spam may optionally use OpenAI's GPT models to analyze messages for spam patterns.
- **Google Gemini Integration**: TG-Spam may optionally use Google Gemini models as an alternative or additional LLM for spam detection. Both OpenAI and Gemini can be used simultaneously.
- **Emoji Count**: Messages with an excessive number of emojis are scrutinized, as this is a common trait in spam messages.
- **Meta checks**: TG-Spam can optionally check the message for the number of links and the presence of images, forwarded messages, etc. If the number of links is greater than the specified limit, or if the message contains images but no text, it will be marked as spam.
- **Custom Lua Plugins**: TG-Spam supports custom spam detection logic through Lua plugins. Users can write their own Lua scripts to detect specific patterns or behaviors without modifying the main codebase.
- **Automated Action**: If a message is flagged as spam, TG-Spam takes immediate action by deleting the message and banning the responsible user.

TG-Spam can also run as a server, providing a simple HTTP API to check messages for spam. This is useful for integration with other tools, not related to Telegram. For more details, see [Running with webapi server](#running-with-webapi-server) section below. In addition, it provides WEB UI to perform some useful admin tasks. For more details see [WEB UI](#web-ui) section below. All the spam detection modules can be also used as a library. For more details, see [Using tg-spam as a library](#using-tg-spam-as-a-library) section below.

## Installation

- The primary method of installation is via Docker. TG-Spam is available as a Docker image, making it easy to deploy and run as a container. The image is available on Docker Hub at [umputun/tg-spam](https://hub.docker.com/r/umputun/tg-spam) as well as on GitHub Packages at [ghcr.io/umputun/tg-spam](https://ghcr.io/umputun/tg-spam).
- Binary releases are also available on the [releases page](https://github.com/umputun/tg-spam/releases/latest).
- TG-Spam can be installed by cloning the repository and building the binary from source by running `make build`.
- It can also be installed using `brew tap umputun/apps && brew install umputun/apps/tg-spam` on macOS.

**Install guide for non-technical users is available [here](/INSTALL.md)**

## Configuration

All the configuration is done via environment variables or command line arguments. Out of the box, the bot has reasonable defaults, so user can run it without much hassle with just a couple of mandatory parameters.

There are some mandatory parameters what has to be set:

- `--telegram.token=, [$TELEGRAM_TOKEN]` - telegram bot token. See below how to get it.
- `--telegram.group=, [$TELEGRAM_GROUP]` - group name/id. This can be a group name (for public groups it will look like `mygroup`) or group id (for private groups it will look like `-123456789`). To get the group id you can use [this bot](https://t.me/myidbot) or others like it. A basic group gets a new id when Telegram upgrades it to a supergroup (supergroup ids start with `-100`), and the bot stops moderating until the setting is updated; when the bot sees the upgrade it logs the new id at `ERROR` level. With `--confdb` the group id is read from the stored `telegram.group` value, and `--telegram.group` does not override it.

As long as theses two parameters are set, the bot will work. Remember to add the bot to the group as an admin, otherwise it will not be able to delete messages and ban users.

There are some important customizations available:

- `--telegram.timeout` / `TELEGRAM_TIMEOUT` sets the HTTP deadline for each Telegram request, including startup and moderation requests. When Telegram is enabled, use `0` for the 30-second default or set a duration of at least 2 seconds. Telegram long polling defaults to 25 seconds. The bot reserves up to 5 seconds (at most half the HTTP deadline), rounds the remaining poll time down to whole seconds, and caps it at 60 seconds. Startup fails if a bot identity, chat, or administrator lookup times out three times. Once running, the bot retries polling after a timeout. With `--confdb`, set the stored `telegram.timeout` value. Restart the bot to apply timeout changes.

- messages the bot is sending. There are several messages user may want to customize:

  - `--message.startup=, [$MESSAGE_STARTUP]` - message sent to the group when bot is started, can be empty
  - `--message.spam=, [$MESSAGE_SPAM]` - message sent to the group when spam detected, optional
  - `--message.dry=, [$MESSAGE_DRY]` - message sent to the group when spam detected in dry mode
  - `--message.warn=, [$MESSAGE_WARN]` - warning message sent to the user on the admin `warn` command
  - `--message.unban=, [$MESSAGE_UNBAN]` - the bot sends this message publicly addressing the unbanned user, optional

- Additionally, you may want to customize the labels (customizable parts of messages) used in messages:

  - `--message.username-label=, [$MESSAGE_USERNAME_LABEL]` - used in public messages (like unban) when bot fails to extract username to mention (default: "User")

By default, the bot reports back to the group with the message `this is spam` and `this is spam (dry mode)` for dry mode. In non-dry mode, the bot will delete the spam message and ban the user permanently. It is possible to suppress those reports with `--no-spam-reply, [$NO_SPAM_REPLY]` parameter.

### Persistence of the data.

The bot stores the list of spam samples, ham samples, approved users, and other meta-information about detected spam and received messages in the database. Both SQLite and PostgreSQL databases are supported. The bot will use SQLite by default, but the user can switch to PostgreSQL by setting the `--db=, [$DB]` parameter. The parameter can be set either to `sqlite://path/to/db.db` or `postgres://user:password@host:port/dbname`. If nothing is set, the bot will use SQLite with the database stored as `tg-spam.db` in the current directory. All the files in the dynamic directory are handled by the bot automatically.

For users of Docker containers, it is recommended to use a mounted volume for this directory and not to set the location to anything else. That is, do not pass `--files.dynamic=` and do not set `$FILES_DYNAMIC`; let `tg-spam` pick the default one. By default, the container will use the internal `/srv/data` directory for this purpose, which should be mounted as a volume to any place on the host filesystem.

### Configuring spam detection modules and parameters

**Message Analysis**

This is the main spam detection module. It uses the list of spam and ham samples to detect spam by using Bayes classifier. The bot loads a preset set of samples by default but can load from custom files using `--files.samples=, [$FILES_SAMPLES]`. There is also a parameter to set minimum spam probability percent to ban the user. If the probability of spam is less than `--min-probability=, [$MIN_PROBABILITY]` (default is 50), the message is not marked as spam. A message with no words the classifier can use, such as a photo without a caption, is not marked as spam by it.

The analysis is active only if both ham and spam samples are present in the database.

When a message contains a Telegram quote (e.g., from an external channel), the quoted text is concatenated with the main message and included in the analysis. A plain reply is judged by the text its sender wrote: the text of the message it replies to cannot get the sender flagged, and neither does it make a short reply count toward approval. That text is still used in the sender's favor: identical short replies are not counted as duplicates when the messages they reply to have different text (a photo caption is not included), and the image, video, audio, link-only and mention-only checks do not flag a reply when the message it replies to has enough text.

Text that Telegram delivers outside the message body is checked as part of the message too: an image or file caption, an article (rich message), a checklist (its title and tasks), and a poll (its question, description, options and quiz explanation). A checklist or poll with no message text is checked on that content alone.

**Spam message similarity check**

This check uses the provided samples and is active by default. The bot compares the message with the samples and if the similarity is greater than `--similarity-threshold=, [$SIMILARITY_THRESHOLD]` (default is 0.5), the message is marked as spam. Setting the similarity threshold to 1 will effectively disable this check.

**Stop Words Comparison**

The bot will check the message for the presence of phrases in the stop words list. This feature is enabled by default with preset stop words, but can be customized through database management.

By default, stop words use substring matching - if a message contains the stop word anywhere, it's flagged as spam. For exact matching (where the entire message must equal the stop word), prefix the word with `=`:

- `buy now` - matches any message containing "buy now" (e.g., "please buy now today")
- `=buy now` - matches only if the entire message is exactly "buy now"

Both matching modes are case-insensitive and normalize multiple spaces to single spaces.

**Combot Anti-Spam System (CAS) integration**

CAS requires an API token for every request. Set `--cas.token=, [$CAS_TOKEN]` to enable the CAS check; without it the check is skipped and the bot logs a warning at startup. To disable CAS entirely, set `--cas.api=, [$CAS_API]` to empty string. With `--confdb`, the stored `cas.api` wins: an empty one, saved by unchecking "CAS Enabled" on the settings page, keeps CAS off after a restart. Checking the box again restores the default URL, not a custom one, and takes effect after a restart.

CAS uses the Combot API key, which belongs to a Telegram account (see [CAS API](https://cas.chat/api)):

1. Sign in to [combot.org](https://combot.org) with Telegram.
2. Open Settings and find the API key block.
3. If it says "No API key generated", press "Reset API key" to create one, then copy the key.

The token is a credential: it is masked in logs, never shown in the web UI, and stored encrypted in the database when `--confdb-encrypt-key` is set. It is not editable in the web UI, and a new token takes effect after a restart.

The default user agent is sometimes blocked by CDNs like CloudFlare. To use a custom User-Agent when querying CAS API, set `--cas.user-agent=, [$CAS_USER_AGENT]` to the desired value.

**OpenAI integration**

Setting `--openai.token [$OPENAI_TOKEN]` or `--openai.apibase [$OPENAI_API_BASE]` enables OpenAI integration. All other parameters for OpenAI integration are optional and have reasonable defaults, for more details see [All Application Options](#all-application-options) section below.

To keep the number of calls low and the price manageable, the bot uses the following approach:

- By default, the OpenAI integration is disabled. To enable it, set `--openai.token` to a valid OpenAI token, or `--openai.apibase` to an OpenAI-compatible server (see below).
-  Only the initial message(s) from a specific user are examined for spam. If `--paranoid` mode is activated, OpenAI will not be utilized at all.
-  The OpenAI check is the final step in the series of checks. By default (if `--openai.veto` is not configured), the bot will not invoke OpenAI if any preceding checks have classified the message as spam. This default setting enhances spam detection, allowing for the identification of more spam messages that might otherwise go unnoticed.
-  Configuring `--openai.veto` alters the workflow. In veto mode, OpenAI is contacted *only* if the message is deemed spam by other checks. OpenAI can veto the spam verdict by answering that the message is not spam. If the request fails, OpenAI contributes no veto. This approach minimizes the occurrence of false positives, resulting in a more meticulous spam detection process.
-  Optionally, the OpenAI check can evaluate the message within the context of previous messages. This is beneficial for identifying spam patterns that may not be evident in the message itself or for avoiding false positives when the context provides additional insights, indicating that the message is not an isolated spam but rather a legitimate part of an ongoing conversation. To activate this feature, set `--openai.history-size=, [$OPENAI_HISTORY_SIZE]` to a positive integer, specifying the number of preceding messages to include. A range of 5-10 should suffice for most scenarios. By default, this feature is disabled.
-  For models that support "thinking mode" (like Gemini 2.5 Flash), you can control the model's reasoning behavior by setting `--openai.reasoning-effort=` to one of the following values: `none` (default, the parameter is not sent and the model uses its own default effort), `off` (sends `reasoning_effort: none` to disable thinking), `low`, `medium`, or `high`. `none` is safe for any model, including ones without reasoning support such as `gpt-4o-mini`, which reject the parameter; `off` works only with models that accept `none`, such as `gpt-6-luna`, while others such as `gpt-6.1-sol`, `gpt-6.2-sol` and `gpt-6.2-astra` reject it. For most spam detection cases on a thinking model that accepts it, `off` is recommended for faster responses. With `--confdb`, this value comes from the database; to change it, run `save-config` without `--confdb` (or `CONFDB`), supplying the full intended configuration, since this replaces the stored settings. TG-Spam also automatically strips all `<thought></thought>` tags from responses, ensuring clean output regardless of the model's reasoning behavior.
- You can specify additional custom prompts to better detect certain spam patterns by using the `--openai.custom-prompt=[$OPENAI_CUSTOM_PROMPT]` parameter. This parameter can be repeated multiple times to add different spam patterns to check for. For example, to detect messages following the pattern "will perform <action> - $1,234", you can add `--openai.custom-prompt="Check if message follows pattern: 'will perform [action] - $[amount]' which is a common spam format"`. Custom prompts are appended to the base system prompt and help guide the AI in identifying specific spam patterns that might be difficult to detect with other methods.
-  Messages shorter than `--min-msg-len` are typically skipped by most content checks because they often lack enough context to classify accurately. Enable LLM checks for short messages with `--openai.check-short-messages` or `--gemini.check-short-messages`. A short message reaches an enabled LLM only if text remains after cleaning and no earlier check has flagged it; stop-word, metadata, Lua, and CAS checks run before the length gate. Veto settings do not affect short-message checks: an earlier spam verdict returns before any LLM runs, while an unflagged short message has no verdict to veto. **Note**: Enabling short-message LLM checks may increase API costs, especially in high-volume environments.

**Local and self-hosted models**: `--openai.apibase` can point to any server with an OpenAI-compatible chat completions API, such as Ollama, so the check runs on a local model. Set `--openai.model` to a model installed on that server. The server must accept the `json_object` response format the bot requests. `--openai.token` can stay empty when the server needs no key, in which case no authorization header is sent. The address is resolved where the bot runs: inside a container, `localhost` is the container itself, not the host. In this example `ollama` is the hostname of an Ollama service on the same docker network as the bot; for a bot running natively next to Ollama use `localhost`:

```
--openai.apibase=http://ollama:11434/v1 --openai.model=llama3.1
```

With `--confdb` these flags do not override the stored `openai.api_base` and `openai.model` values; change the stored ones and restart.


**Gemini integration**

Setting `--gemini.token [$GEMINI_TOKEN]` enables Google Gemini integration. Gemini can be used alongside or instead of OpenAI. If both tokens are set, all eligible LLMs will be checked and their results resolved according to `--llm.consensus`. All other parameters are optional and have reasonable defaults, for more details see [All Application Options](#all-application-options) section below.

- By default, the Gemini integration is disabled. To enable it, set `--gemini.token` to a valid Google Gemini API key.
- The Gemini check follows the same workflow as OpenAI: it runs as one of the final checks in the detection pipeline.
- Configuring `--gemini.veto` enables veto mode for Gemini, identical to OpenAI's veto behavior.
- The `--gemini.history-size` parameter works the same way as `--openai.history-size`, providing conversation context to Gemini.
- Custom prompts can be added via `--gemini.custom-prompt=[$GEMINI_CUSTOM_PROMPT]`, same as with OpenAI.
- Short message checking can be enabled with `--gemini.check-short-messages`.
- The default model is `gemma-4-31b-it`. You can change it with `--gemini.model=[$GEMINI_MODEL]`.

**Jev integration**

Setting `--jev.token [$JEV_TOKEN]` enables [jev](https://docs.typesafe.ai), a decision model rather than a text generator. Where OpenAI and Gemini are asked to write a JSON verdict, jev is asked a typed question and returns a bare probability, which TG-Spam thresholds itself. It can be used alongside or instead of the other providers and participates in `--llm.consensus` the same way.

- By default the jev integration is disabled. To enable it, set `--jev.token` to a valid typesafe.ai API key. Setting `--jev.apibase` alone does NOT enable it, so pointing at a proxy without a credential cannot turn the provider on by accident.
- One spam question is asked, plus the optional gibberish question below. `--jev.question` carries the spam question and `--jev.criteria-spam` / `--jev.criteria-ham` describe the two sides. All three ship with the text the threshold below was measured against; changing any of them invalidates that measurement.
- `--jev.threshold` defaults to `0.30`. Start there. If legitimate messages are flagged, raise it, for example to `0.35`; if spam is missed, try lowering it toward `0.25`. A higher threshold flags fewer messages, which can also let more spam through; a lower one catches more potential spam but can flag more legitimate messages. Review the results in your chat after adjusting it. The default was chosen from a small replay of one chat rather than a separate validation set, and that replay preserved the newline between a post and its quote where production `cleanText` removes it, so its counts do not establish production error rates for this default.
- `--jev.model` pins a version such as `jev-1.13.0` and should never be an alias: an alias moves and silently changes what a tuned threshold means. The model the API actually resolved is logged at debug level on every check.
- `--jev.veto`, `--jev.history-size` and `--jev.check-short-messages` behave exactly as their OpenAI and Gemini counterparts.
- `--jev.gibberish-threshold` (off by default, `0`) adds a second question to the same jev call: is the message random letter groups that are not words in any language, like `dsfg dfgh ewrt xczv dsfh`. A gibberish probability at or above the threshold marks the message as spam, whatever the spam question says; below it, the spam question decides as usual. `0.50` is a reasonable start: replayed on 1,061 distinct inputs rebuilt from six days of one chat's messages (15+ characters, deduplicated), it flagged only the one gibberish post; in a separate set of hand-written test messages, slang, laughter, repeated letters, code and text typed in the wrong keyboard layout all stayed below it. Gibberish made of Cyrillic letters (`фыва олдж`) scores lower and is mostly missed at `0.50`. The question wording is fixed, since the threshold was measured against it. It requires `--jev.history-size=0`, because history is sent as part of the judged message. The question is not asked for messages with quoted text, because that text is sent together with the message and would be judged as the sender's own; a gibberish post with a quote is therefore not caught by the gibberish question. A plain reply is judged by its own text. Like every jev check it only sees messages at least `--min-msg-len` long (default 50; the example above is 24) unless `--jev.check-short-messages` is set. In veto mode jev runs only on messages other checks already flagged, except short messages with `--jev.check-short-messages`, so without that flag the gibberish question cannot catch a first message in veto mode.
- `--jev.retry-count` is total attempts, not retries after the first, and every error is retried regardless of its HTTP status. That is the behavior shared with the other providers, not something specific to jev.

**LLM consensus**

When multiple LLM providers are eligible for the same message, TG-Spam resolves their results with `--llm.consensus=[$LLM_CONSENSUS]`:

- `any` is the default. If any eligible LLM disagrees with the base decision, the base decision flips.
- `all` requires all eligible LLMs to agree before the base decision flips.
- Eligibility still depends on each provider's own settings, such as `--openai.veto`, `--gemini.veto`, `--jev.veto`, and the short-message flags.
- Each LLM request is subject to `--llm.request-timeout` (default 30s). If a provider does not respond in time, the request is cancelled and that provider contributes no flip. Under `any` another provider can still flip the base decision; under `all` the missing flip prevents one.


**Emoji Count**

If the number of emojis in the message is greater than `--max-emoji=, [$MAX_EMOJI]` (default is 2), the message is marked as spam. Setting the max emoji count to -1 will effectively disable this check. Note: setting it to 0 will mark all the messages with any emoji as spam.

**Minimum message length**

This is not a separate check, but rather a parameter to control the minimum message length. A message shorter than `--min-msg-len=, [$MIN_MSG_LEN]` (default is 50) skips the similarity check and the classifier, and an LLM checks it only if the `check-short-messages` option of that LLM is on. The other checks still run, so a short message can still be marked as spam. Setting the min message length to 0 disables this limit. When `--max-short-msg-count` is set, `--min-msg-len` must be 2 or more (see Short message flood detection). The limit is needed to avoid false positives on short messages.

**Note**: Messages shorter than `--min-msg-len` will not count towards user approval when `--first-messages-count` is configured. This prevents users from becoming approved by sending multiple short messages (like "hi", "ok", "yes") that bypass meaningful spam detection. Only messages that meet the minimum length requirement will increment the user's message count for approval purposes.

**Maximum links in message**

This option is disabled by default. If set to a positive number, the bot will check the message for the number of links. If the number of links is greater than `--meta.links-limit=, [$META_LINKS_LIMIT]` (default is -1), the message will be marked as spam. Setting the limit to -1 will effectively disable this check.

**Maximum mentions in message**

This option is disabled by default. If set to a positive number, the bot will check the message for the number of mentions (@username). If the number of mentions is greater than `--meta.mentions-limit=, [$META_MENTIONS_LIMIT]` (default is -1), the message will be marked as spam. Setting the limit to -1 will effectively disable this check.

**Links only check**

This option is disabled by default. If `--meta.links-only` set or `env:META_LINKS_ONLY` is `true`, the bot will check the message for the presence of any text. If the message contains links but no text, it will be marked as spam.

**Mention only check**

This option is disabled by default. If `--meta.mention-only` set or `env:META_MENTION_ONLY` is `true`, the bot will check messages that contain at least one mention (@username). If the message is nothing but mentions plus trivial content (digits, whitespace or punctuation in any position, e.g. `@user 3`), it will be marked as spam. Messages with real words alongside the mention (e.g. `@user thanks`) are not affected.

**Image only check**

This option is disabled by default. If `--meta.image-only` set or `env:META_IMAGE_ONLY` is `true`, the bot will check the message for the presence of any image. If the message contains images with text shorter than `--min-msg-len` (default: 50 characters), it will be marked as spam. This catches common spam patterns like promotional images with just "@username" as caption.

By default the image caption threshold equals `--min-msg-len`. Use `--meta.image-text-len` (`env:META_IMAGE_TEXT_LEN`) to set a separate threshold for image captions without changing `--min-msg-len`; a value of `0` (the default) keeps using `--min-msg-len`. This is useful when spam hides the pitch inside the image and the caption is a short lure that lands right at the `--min-msg-len` boundary.

**Video only check**

This option is disabled by default. If `--meta.video-only` set or `env:META_VIDEO_ONLY` is `true`, the bot will check the message for the presence of any video or video notes. If the message contains videos with text shorter than `--min-msg-len` (default: 50 characters), it will be marked as spam.

Telegram delivers an album as a separate message per item, and the caption is usually on one item only. Once a captioned photo or video from an album passes as ham, later items of the same album and media type from the same sender are not checked at all, by these or any other checks, when they carry no text, are not edits and have nothing attached besides the media (no forward, buttons, document, audio and so on). A spam verdict on any item of the album turns this exemption off for the rest of that album.

**Document only check**

This option is disabled by default. If `--meta.document-only` set or `env:META_DOCUMENT_ONLY` is `true`, the bot will check the message for the presence of any document (file attachment). If the message contains a document with text shorter than `--min-msg-len` (default: 50 characters), it will be marked as spam. A forwarded document is checked the same way, since Telegram delivers the original caption as message text. Note: Telegram also sets the document field for GIFs, so a GIF without a long enough caption is flagged too. Only text the sender wrote counts toward the threshold: quoted and reply-to text is excluded, so replying to a long message does not exempt a caption-less file.

Enabling this check also changes what reaches the rest of the pipeline. A file or GIF posted without a caption used to be dropped on intake; with the check on it is passed through, so it is stored in the message locator and counts toward `--max-short-msg-count` if that is configured. Checks that do not need message text also run against it: stopword matching (which also matches the username and user ID), the username-symbols check, Lua plugins, and CAS. None of them is enabled on a stock installation; each requires configuration, CAS a `--cas.token`. Any of these checks can produce a spam verdict and, in normal mode, a permanent ban. For a caption-less file shorter than `--min-msg-len`, the document check flags it and the detector returns before the LLM path. Neither OpenAI nor Gemini runs, and their veto settings cannot override the verdict, regardless of either provider's `check-short-messages` setting. With the check off, a directly posted caption-less file is still dropped on intake, exactly as before. A forwarded one, or one attached to a reply to a message from another chat, is admitted on its own regardless of this option. That behavior predates this option, which neither adds nor removes it.

**Audio only check**

This option is disabled by default. If `--meta.audio-only` set or `env:META_AUDIO_ONLY` is `true`, the bot will check the message for the presence of any audio files. If the message contains audio files with text shorter than `--min-msg-len` (default: 50 characters), it will be marked as spam.

Enabling this check also admits caption-less audio files for evaluation. An admitted audio file is stored in the message locator, counts toward `--max-short-msg-count` if that is configured, and goes through the checks that do not need message text: stopword matching, the username-symbols check, Lua plugins, and CAS when `--cas.token` is set. With the check off, a directly posted caption-less audio file is dropped on intake. A forwarded one, or one attached to a reply to a message from another chat, is admitted regardless of this option. Quoted and replied-to text counts toward the length threshold, so a caption-less audio file posted as a reply to a long message is not flagged by this check.

**Contact only check**

This option is disabled by default. If `--meta.contact-only` set or `env:META_CONTACT_ONLY` is `true`, the bot will check the message for the presence of shared contacts (vCards). If the message contains a shared contact but no text of its own, it will be marked as spam.

Enabling this check also admits text-less contact messages for evaluation. An admitted contact is stored in the message locator, counts toward `--max-short-msg-count` if that is configured, and goes through the checks that do not need message text: stopword matching, the username-symbols check, Lua plugins, and CAS when `--cas.token` is set. With the check off, a directly posted contact is dropped on intake. A forwarded one, or one attached to a reply to a message from another chat, is admitted regardless of this option. Text written by someone else and quoted by the sender does not count as text for this check.

**Forward check**

This option is disabled by default. If `--meta.forward` set or `env:META_FORWARD` is `true`, the bot will check if the message forwarded. If the message is a forward, it will be marked as spam.

**Keyboard check**

This option is disabled by default. If `--meta.keyboard` set or `env:META_KEYBOARD` is `true`, the bot will check if the message contains a keyboard (buttons). If the message contains a keyboard, it will be marked as spam.

**Username symbols check**

This option is disabled by default. If `--meta.username-symbols` set or `env:META_USERNAME_SYMBOLS` is set to a string of prohibited symbols (e.g., "@#$"), the bot will check if the username contains any of these symbols. If the username contains any of the prohibited symbols, the message will be marked as spam.

**Giveaway check**

This option is disabled by default. If `--meta.giveaway` is set or `env:META_GIVEAWAY` is true, the bot will check the message is a giveaway. If it is a giveaway, it will be marked as spam. 

**External reply check**

This option is disabled by default. If `--meta.external-reply` is set or `env:META_EXTERNAL_REPLY` is `true`, the bot will check if the message replies to a message from another chat (Telegram's `external_reply`). If it does, it will be marked as spam. This targets spammers who reply to a post in an external channel and add a short comment, since the referenced content itself is not available for content checks.

**Sticker check**

This option is disabled by default. If `--meta.sticker` is set or `env:META_STICKER` is `true`, any sticker message is marked as spam. This targets spammers who create a sticker pack with an ad image and post that sticker, since a sticker carries no text for the content checks to read. Only users who are not yet approved are checked; in `--paranoid` mode stickers from approved users are flagged too.

Enabling this check also admits sticker messages for evaluation. An admitted sticker is stored in the message locator, counts toward `--max-short-msg-count` if that is configured, and goes through the checks that do not need message text: stopword matching, the username-symbols check, Lua plugins, and CAS when `--cas.token` is set. With the check off, a directly posted sticker is dropped on intake. A forwarded one, or one attached to a reply to a message from another chat, is admitted regardless of this option. A sticker posted with a quote at least `--min-msg-len` long is checked together with the quoted text, so an LLM in veto mode can clear it.

**Multi-language words**

Using words that mix characters from multiple languages is a common spam technique. To detect such messages, the bot can check the message for the presence of such words. This option is disabled by default and can be enabled with the `--multi-lang=, [$MULTI_LANG]` parameter. Setting it to a number above `0` will enable this check, and the bot will mark the message as spam if it contains words with characters from more than one language in more than the specified number of words.

**Prohibited languages**

This option is disabled by default (empty list). For a chat that expects a single script, such as an English-only or Cyrillic-only group, the bot can block messages written in scripts that do not belong there. Set `--prohibited-langs=, [$PROHIBITED_LANGS]` to a comma-separated blocklist of scripts to enable it. A message is marked as spam once it contains at least `--prohibited-langs-min` (default 3) letters from any single prohibited script.

The blocklist accepts friendly aliases: `chinese` (Han), `russian` and `ukrainian` (both Cyrillic), `arabic` (Arabic), `korean` (Hangul), `japanese` (Hiragana and Katakana), `hebrew`, `thai`, and `greek`. Raw `unicode.Scripts` names, such as `Cyrillic`, `Arabic`, or `Devanagari`, are also accepted, and names are matched case-insensitively. An unknown script or alias name is rejected and the bot refuses to start.

The check works at the Unicode script level, not the language level, so languages that share a script cannot be told apart: English, French, and German all use the Latin script. It is meant for a chat that expects one script and wants to block others (for example a Latin-script chat blocking Han or Cyrillic), so you list the scripts you never expect to see rather than individual Latin-alphabet languages.

Note: `chinese` resolves to the Han script, which is shared with Japanese kanji, so a blocklist that includes `chinese` also matches kanji in Japanese text.

Only letters count toward the threshold; digits, punctuation, and emoji are ignored. There is no minimum-length gate, so even a short message reaches the threshold with only a few prohibited-script letters; raise `--prohibited-langs-min` if the check is too aggressive for a chat that occasionally mixes scripts. The check is a hard block: when it triggers, the message is marked as spam immediately and the LLM checks are bypassed, so a confirmed prohibited-script message cannot be vetoed. In the default configuration it applies to non-approved users only; in `--paranoid` mode, or with `--first-message-only` disabled, it also applies to approved users, like every other content check.

**Duplicate message detection**

This option is disabled by default. When enabled, the bot tracks messages from each user and marks as spam if the same message is repeated multiple times within a time window. This is useful for detecting spam bots that send the same message repeatedly.

**Important**: Duplicate detection is a behavioral check that runs for **all users**, including approved users. This differs from content-based checks (similarity, classifier, OpenAI, Gemini) which are skipped for approved users for performance reasons. The rationale is that approved users can still exhibit spam behavior by sending duplicate messages, and this pattern should be detected regardless of trust status.

Messages with no text of their own are not counted: media without a caption, including media posted as a reply or with a quote. In a photo album with a caption on only one photo, that caption counts once, and an album without captions is not counted at all. An album with the same caption on every photo counts each photo.

Configure with:
- `--duplicates.threshold=, [$DUPLICATES_THRESHOLD]` (default: 0, disabled) - Number of identical messages to trigger spam detection
- `--duplicates.window=, [$DUPLICATES_WINDOW]` (default: 1h) - Time window for tracking duplicate messages

**Short-message flood detection**

This option is disabled by default. When enabled, the bot bans an unapproved user who has accumulated too many short messages without graduating to "approved" status. This catches spammers who probe a channel with innocuous one-word messages ("hi", "hello", "yo") that individually evade content-based checks and the duplicate detector.

Media-only messages (a photo or video with no caption) count as short messages too, since image flooding is the same probing pattern without text. An unapproved user posting several caption-less photos will reach the threshold. Album items skipped under the album rule in the video only check above do not count. A caption-less file or GIF posted directly counts only when `--meta.document-only` is enabled; without it, it is dropped before the counter sees it. A forwarded one, or one attached to a reply to a message from another chat, is admitted regardless of that option and counts either way. A contact card follows the same rule with `--meta.contact-only`, and a sticker with `--meta.sticker`.

**Important**: this check requires the first-message evaluation path (`--first-messages-count > 0` or `--first-message-only`); `--paranoid` mode is incompatible and rejected at startup. When it is enabled, the configuration also requires `--min-msg-len` of 2 or more, so that non-empty text can count as short; 0 and 1 are rejected at startup, which also rejects the media-only counting that 1 allowed. With `--confdb`, CLI flags do not override these two settings: if short-message flood detection is enabled with a stored `min_msg_len` of 0 or 1, change and save it through the web settings before upgrading, or startup will fail. A stored 0 is kept on load, like any other explicitly saved value. The risk window for naturally terse legitimate users is bounded to the evaluation period; once approved, the check skips for the rest of that user's lifetime.

Configure with:
- `--max-short-msg-count=, [$MAX_SHORT_MSG_COUNT]` (default: 0, disabled) - Ban after N short messages from an unapproved user

Recommended config: `--max-short-msg-count=3 --first-messages-count=2 --min-msg-len=50`.

**Reaction spam detection**

This option is disabled by default. When enabled, the bot tracks emoji reactions from each user and marks them as a spammer if they exceed the reaction threshold within a time window. This targets bots that never post messages but mass-react to posts to attract attention to their profile (which contains spam in the bio).

Only applies to unapproved users — approved users are exempt from reaction spam detection.

Reaction bans are reported to the admin chat with the same `change ban` and `info` buttons as message-based bans, so a wrongly banned reaction spammer can be unbanned and approved straight from the notification (`change ban` opens an unban/keep-banned confirmation). In soft-ban mode the notification starts with `restricted` instead of `permanently banned`, because the user is restricted, not banned.

Note: the bot always subscribes to `message_reaction` updates from Telegram on startup, regardless of whether `--reactions.max-reactions` is set. This is a change from previous versions where no reaction updates were requested.

Configure with:
- `--reactions.max-reactions=, [$REACTIONS_MAX_REACTIONS]` (default: 0, disabled) - Max reactions per user in window to trigger spam ban
- `--reactions.window=, [$REACTIONS_WINDOW]` (default: 1h) - Time window for reaction spam detection

**Abnormal spacing check**

This option is disabled by default. If `--space.enabled` is set or `env:SPACE_ENABLED` is true, the bot will check if the message contains abnormal spacing. Such spacing is a common spam technique that tries to split the message into multiple shorter parts to avoid detection. The check calculates the ratio of the number of spaces to the total number of characters in the message, as well as the ratio of the short words. Thresholds for this check can be set with:
- `--space.short-word` (default:3) - the maximum length of a short word
- `--space.ratio` (default:0.3) - the ratio of spaces to all characters in the message
- `--space.short-ratio` (default:0.7) - the ratio of short words to all words in the message
- `--space.min-words` (default:5) - the minimum number of words in the message to trigger the check

### Sensitive Information Encryption in Database

The bot supports encryption of sensitive fields when storing configuration in the database. This is useful when you want to store API tokens and other credentials securely. To enable encryption, set the `--confdb-encrypt-key` parameter or `CONFDB_ENCRYPT_KEY` environment variable to a secure master key.

```bash
# Enable encryption with environment variable (preferred method)
export CONFDB_ENCRYPT_KEY="your-secure-master-key-at-least-20-chars"
./tg-spam --confdb ...

# Or with command line parameter (less secure, visible in process list)
./tg-spam --confdb-encrypt-key="your-secure-master-key-at-least-20-chars" --confdb ...
```

When encryption is enabled, sensitive fields like Telegram token, OpenAI token, Gemini token, and server auth hash are automatically encrypted in the database and decrypted when loaded. This provides an extra layer of protection for your credentials, especially in shared database environments.

Every settings group is persisted in `--confdb` mode, including the groups added with the master merge: Gemini, LLM consensus, Report, Duplicates, Delete join/leave messages, Meta contact-only and giveaway checks, and aggressive cleanup. For example, the `save-config` subcommand can bootstrap a database with Gemini enabled:

```bash
# Bootstrap a scratch DB with Gemini persisted, then run with --confdb
export CONFDB_ENCRYPT_KEY="your-secure-master-key-at-least-20-chars"
./tg-spam save-config --gemini.token=your-gemini-key --gemini.model=gemini-2.0-flash \
    --llm.consensus=all --report.enabled --duplicates.threshold=3 \
    --telegram.token=your-telegram-token --telegram.group=your-group
./tg-spam --confdb --telegram.group=your-group
```

On subsequent `--confdb` starts the bot loads every persisted group from the database; transient flags (paths, server listen address, debug flags) still come from the CLI. Credentials passed on the command line or through the environment (`--telegram.token`, `--openai.token`, `--gemini.token`, `--jev.token`, `--cas.token`, `--server.auth`, `--server.auth-hash`) override the database for the running process only: saving settings from the web UI never writes them to the database, and a reload keeps them. To store one in an existing config, run `save-config --confdb` with the same `--db`, `--instance-id` and `--confdb-encrypt-key`; plain `save-config` builds the whole config from CLI flags and replaces everything set in the web UI, so use it only to seed a fresh database. See [db-conf.md](db-conf.md) for the full persisted settings inventory and the CLI/DB precedence rules. Note that not every persisted field has a form input on the `/settings` page. In `--confdb` mode, CLI flags don't override Telegram idle and timeout values, message templates, OpenAI/Gemini prompts and tuning, or abnormal-spacing thresholds; to change those fields in an existing configuration, edit them in the database and restart the bot. The "Settings UI vs CLI-only Fields" section in db-conf.md lists the full inventory.

#### Security Details

- Uses industry-standard AES-GCM encryption with Argon2id key derivation
- Creates instance-specific encryption keys to prevent cross-instance decryption
- Requires a minimum key length of 20 characters to ensure adequate security
- Environment variables are preferred over command-line parameters to prevent key exposure

> **Important**: The encryption key must be kept secure and consistent across restarts. If the key changes, previously encrypted settings cannot be decrypted. For production use, consider using a secrets management system.

### Database Migration for samples (spam and ham), stop words and exclude tokens, after version (v1.16.0+)

Starting from version 1.16.0, the bot has transitioned from using multiple text files to a fully database-driven architecture. Previously separate files for spam/ham samples, stop words, and excluded tokens are now stored directly in the database alongside other bot data.

#### Migration Control

The migration process can be controlled using the `--convert` parameter (or the `CONVERT` environment variable), which accepts the following values:
- `enabled` (default): Performs migration during startup if needed, then continues normal operation
- `disabled`: Skips all migration, requires data to be already present in the database
- `only`: Performs migration and exits immediately after completion, useful for maintenance tasks

With `--confdb`, the mode stored in the database is used, and neither `--convert` nor `CONVERT` overrides it.

#### Migration Process

During the first startup after upgrading to v1.16.0, the bot automatically:
1. Migrates all existing data from text files to the database.
2. Renames the processed files to `*.loaded` to prevent duplicate loading.
3. Continues operation using only the database for all data access.

New installations come with all necessary samples and configuration preloaded in the database, eliminating the need for separate text files.

If a user renames any `*.loaded` files back to their original `.txt` extension, the bot will detect them during the next startup and perform a fresh migration. This process:
1. Clears the corresponding dataset in the database (e.g., spam samples, stop words).
2. Loads the content from the renamed files.
3. Renames the files to `*.loaded` again.

This behavior allows resetting and reloading specific datasets if needed while maintaining database consistency.

The stop words and excluded tokens files are skipped when they are byte-identical to the `*.loaded` file next to them, unless the database holds no entries of that type. Such a copy reappears when the updater syncs its samples repository again, and importing it would undo the stop phrases and ignored words changed in the web UI since. The file is still renamed to `*.loaded`. A file with any change is imported as described above and replaces those edits. A samples directory that is not persisted has no `*.loaded` files after the container is recreated, so the import still runs there on every recreate: mount `/srv/data` as a volume (with Postgres too) and do not set `--files.samples` to `/srv/preset`.

The database-driven architecture offers several benefits:
-  Simplified data management through a single storage solution.
-  Improved performance with optimized database access.
-  Enhanced reliability by eliminating file I/O operations.
   Easier system migration and backup by transferring a single `tg-spam.db` file.

#### Troubleshooting Migration Issues

If you encounter errors like `no persistent spam or ham samples found in the store` when upgrading to v1.16.0+, try one of these solutions:

**For standalone installations:**
1. Download sample data files from [this repository](https://github.com/umputun/tg-spam/tree/master/data) and place them in your data directory
2. Run tg-spam specifying `--files.dynamic=/path/to/data` for the first run (`--files.samples` defaults to the same path)
3. After successful migration, the bot will rename files to `*.loaded` and store their content in the database
4. For subsequent runs, you can omit these parameters as data is already in the database

**For Docker installations:**
1. Make sure your volumes are correctly mounted to persist the database file
2. For existing installations that were using dynamic files, ensure your `docker-compose.yml` includes:
   ```yaml
   volumes:
     - ./var/tg-spam:/srv/dynamic
   ```
3. If migration issues persist, you can clear everything and let the preset samples load by removing the database file
4. For new installations, the preset samples will be loaded automatically

### Admin chat/group

Optionally, user can specify the admin chat/group name/id. In this case, the bot will send a message to the admin chat as soon as a spammer is detected. Admin can see all the spam and all banned users and could also unban the user, confirm the ban or get results of spam checks by clicking a button directly on the message.

To allow such a feature, `--admin.group=,  [$ADMIN_GROUP]` must be specified. This can be a group name (for public groups), but usually it is a group id (for private groups) or personal accounts. Prefer a supergroup (its id starts with `-100`): Telegram upgrades a basic group to a supergroup on some setting changes, the id changes with it, and admin notifications fail until the configured admin group id is updated and the bot restarted. With `--confdb` that is the stored `admin.admin_group` value, which `--admin.group` does not override.

<details markdown>
  <summary>Screenshots</summary>

![ban-report](https://github.com/umputun/tg-spam/raw/master/site/docs/ban-report.png)

![change-ban](https://github.com/umputun/tg-spam/raw/master/site/docs/change-ban.png)

![unban-confirmation](https://github.com/umputun/tg-spam/raw/master/site/docs/unban-confirmation.png)
</details>

**non-clickable spam text**

Spam often carries links, and a link in an admin chat report opens with a single tap. With `--admin.no-links` (`$ADMIN_NO_LINKS`, also on the Behavior tab of the web settings), the bot shows the spam text and the spam check details in admin chat reports as a code block, which Telegram clients do not turn into links. This applies to ban notifications, `/spam` reports, user report notifications, and the check details added by the "info" and "unban" buttons. Edits that append to a report keep its existing code blocks, even after the option is turned off. Newly added check details and notifications rebuilt when reports change use the current option. The link to the banned user or channel on the first line and the buttons work as before. The option is off by default.

**admin commands**

* Admins can reply to the spam message with the text `spam` or `/spam` to mark it as spam. This is useful for training purposes as the bot will learn from the spam messages marked by the admin and will be able to detect similar spam in the future. The same `spam` or `/spam` text from a regular user posting under his own account does not mark the message as spam; it is an alias for `report` and behaves exactly like it (see [User Spam Reporting](#user-spam-reporting)).

* Replying to the message with the text `ban` or `/ban` will ban the user who sent the message. This is useful for post-moderation purposes. Essentially this is the same as sending `/spam` but without adding the message to the spam samples file.

* Replying to the message with the text `warn` or `/warn` will remove the original message, and send a warning message to the user who sent the message. This is useful for post-moderation purposes. The warning message is defined by `--message.warn=, [$MESSAGE_WARN]` parameter.

**linked channel admin rights**

If the monitored group is a discussion group linked to a Telegram channel, the linked channel automatically receives admin-like rights. When the channel owner sends commands "as the channel" in the discussion group, the bot recognises the channel identity and grants it the same privileges as a superuser. This means the linked channel can use `/ban`, `/spam`, and `/warn` commands without being explicitly listed in `--super=`. The linked channel is resolved at startup via the Telegram Bot API `getChat` method, and no additional configuration is required. Regular messages posted by the linked channel also skip spam checking, similar to anonymous admin posts from the group itself. The bot never bans the linked channel or the group itself: `/spam`, `/ban` or `/warn` in reply to their posts, or a forward of such a post to the admin chat, deletes the post without a ban, and user reports of such posts are rejected.

**aggressive cleanup**

When admins use `/spam` or `/ban` commands, the bot can optionally delete all recent messages from the banned user. This feature is disabled by default and can be configured with:
- `--aggressive-cleanup` - Enable deletion of spammer's recent messages when banned
- `--aggressive-cleanup-limit=` (default: 100) - Maximum number of messages to delete per user

When enabled, the bot will:
1. Ban the user as usual
2. Asynchronously delete up to the specified number of recent messages from that user
3. Send a notification to the admin chat showing how many messages were deleted
4. Apply rate limiting (30 messages/second) to respect Telegram API limits

### Updating spam and ham samples dynamically

The bot can be configured to update spam samples dynamically. To enable this feature, reporting to the admin chat must be enabled (see `--admin.group=,  [$ADMIN_GROUP]` above. If any of privileged users (`--super=, [$SUPER_USER]`) forwards a message to admin chat (the legacy way) or reply to the message with `/spam` or `spam` text (the modern way), the bot will add this message to the internal spam samples and reload it. This allows the bot to learn new spam patterns on the fly. In addition, the bot will do the best to remove the original spam message from the group and ban the user who sent it. It does this even when saving the spam sample fails (for example, a read-only database), and the admin chat summary names a delete or ban Telegram rejected. In dry run and training mode the summary is tagged `[dry run]` or `[training]` and says the user would have been banned, since neither mode bans; training still deletes the message when the bot locates it. To locate the original message and its sender, tg-spam keeps the list of latest messages (in fact, it stores hashes) associated with the user id and the message id. This information is used to find the original message and ban the user. If the lookup fails (e.g. after a bot restart or network gap) but Telegram's `ForwardOrigin` provides the original sender's user ID (i.e. the sender hasn't hidden forwards), the bot will still ban the user and update spam samples (dry run does neither, training mode skips the ban), but it won't be able to delete the original message automatically. In this case, the bot posts a warning in the admin chat asking the admin to delete the original message manually. If the lookup matches a message from another chat, such as a testing chat, the bot does nothing with it and asks the admin to reply to the message with `/spam` in the main group. There are two parameters to control the lookup of the original message: `--history-duration=  (default: 24h) [$HISTORY_DURATION]` and `--history-min-size=  (default: 1000) [$HISTORY_MIN_SIZE]`. Both define how many messages to keep in the internal cache and for how long. In other words - if the message is older than `--history-duration=` and the total number of stored messages is greater than `--history-min-size=`, the bot will remove the message from the lookup table. The reason for this is to keep the lookup table small and fast. The default values are reasonable and should work for most cases.

Updating ham samples dynamically works differently. If any of privileged users unban a message in admin chat, the bot will add this message to the internal ham samples, reload it and unban the user. This allows the bot to learn new ham patterns on the fly.

All samples are stored in the database, which can be specified using the `--db=, [$DB]` parameter.

### User Spam Reporting

Regular users can report potential spam messages to moderators by replying to a suspicious message with `/report`, `report`, `/spam` or `spam`. This feature provides a crowdsourced approach to spam detection, complementing automated spam filters.

To enable user spam reporting, set `--report.enabled` to `true` and configure an admin chat using `--admin.group=`. When enabled:

1. Users reply to suspicious messages with `/report` or `/spam` to flag them for review
2. The bot tracks all reports for each message
3. When the number of unique reporters reaches the threshold (configurable via `--report.threshold=`), the bot sends a notification to the admin chat and mentions all superusers configured by username
4. Admins can review the reported message and take action using inline buttons:
   - **Approve Ban**: Immediately ban the reported user and delete the reported message
   - **Reject**: Reject this report without taking action
   - **Ban Reporters**: Open a dialog to select and ban a specific reporter who may be abusing the reporting system (requires confirmation)

With `--dry` or `--training`, **Approve Ban** neither bans the user nor deletes the message; the report is resolved and the notification reads "would have been banned (dry)" or "would have been banned (training)". If Telegram rejects the ban, nothing is deleted, the report and its buttons stay, and the notification gets a "ban failed: <reason>" line, so the admin can press **Approve Ban** again.

Only superusers configured by username can be included as Telegram `@username` mentions. Numeric IDs do not provide a username.

Users can report posts made on behalf of a channel. The report identifies the channel, and an approved report or the auto-ban threshold bans it from posting in the group. Channels are banned even in soft-ban mode, since Telegram cannot restrict channel senders. Posts made as the group itself or its linked channel can't be reported by users; admins handle them with `/spam`.

Reports are accepted only in the monitored group. A report command sent in any other chat the bot is a member of, testing chats included, is ignored.

#### Advanced Reporting Features

- **Approved Users Only**: Only users who have been automatically approved can submit reports. This is always enabled to prevent malicious actors from abusing the report system. Users are automatically approved after successfully sending a few non-spam messages (the threshold is configured via `--first-messages-count`, which defaults to 1 if `--first-messages` is enabled).

- **Auto-Ban Threshold**: Automatically ban reported users when a higher threshold is reached using `--report.auto-ban-threshold=`. When configured, the bot will automatically delete the message and ban the user once this many reports are received, without requiring admin approval. This threshold must be greater than or equal to the manual approval threshold (`--report.threshold`) or set to 0 to disable. The bot respects soft-ban mode when configured. With `--dry` or `--training` the auto-ban neither bans nor deletes, and the admin notification says the user would have been banned. The bot attempts to delete the message before the auto-ban, so a rejected ban does not undo a successful deletion; the notification then says the user was not banned and gives the reason.

  Example: `--report.threshold=2 --report.auto-ban-threshold=5` will notify admins after 2 reports but automatically ban after 5 reports.

The reporting system includes rate limiting to prevent abuse. Each user can submit up to `--report.rate-limit=` reports (default: 10) within `--report.rate-period=` (default: 1 hour). The report command message is automatically deleted to keep the chat clean.

All reports are stored in the database for audit purposes and can help identify patterns of spam or abuse over time.

### Warn-Driven Auto-Ban

The admin `/warn` command can optionally escalate to an automatic ban once a user has accumulated enough warnings within a sliding time window. This complements `--report.auto-ban-threshold` (which aggregates user `/report` submissions for one message) by tracking admin warnings per user across messages.

The feature is disabled by default. To enable it, set `--warn.threshold` / `$WARN_THRESHOLD` to a positive number and adjust `--warn.window` / `$WARN_WINDOW` (default: `720h`). When enabled:

1. Each `/warn` issued by an admin is recorded in the `warnings` table together with the user/channel id and timestamp
2. After recording the warning, the bot counts how many warnings the same user has received within the configured window
3. If the count reaches `--warn.threshold=` (i.e. `count >= threshold`), the bot bans the user immediately, respecting `--training`, `--dry`, and `--soft-ban` modes
4. A notification is posted to the admin chat in the form `**warn auto-banned** @user (12345) after N warns within <window>`. The verb adapts to the active mode: `auto-would have banned` in dry mode, `auto-would have banned (training)` in training mode, and `auto-restricted` for users in soft-ban mode (channels still fall through to `auto-banned` because Telegram has no restrict variant for channel senders).

Example: `--warn.threshold=3 --warn.window=168h` bans a user once they accumulate three warnings within a week (the third warn triggers the ban).

Notes:

- The default `--warn.threshold=0` preserves the original `/warn` behavior exactly: a warning message is posted and the offending message is deleted, but no warning is recorded and no auto-ban is performed.
- Warnings issued before the window expires are counted; older rows are pruned opportunistically by the storage layer. The storage retention is capped at one year, so configuring `--warn.window` beyond `8760h` is not supported.
- Unlike `/spam`, `/warn` does not update spam samples — warnings reflect admin policy, not spam content.
- Repeat bans are intentional: if an already-banned user is warned again, the threshold check fires again and re-bans them. Telegram treats banning an already-banned user as a no-op, so this is safe and serves as audit visibility for repeat offenders.
- Toggling `--warn.threshold` from `0` to a positive value (or vice versa) requires a process restart: the warnings storage is wired only at startup. Runtime changes via the settings UI are persisted but take effect only after the next restart.

### Lua Plugins Support

TG-Spam supports custom spam detection through Lua plugins. This allows users to extend the spam detection capabilities without modifying the Go codebase.

To enable Lua plugins:
1. Create your Lua scripts and place them in a directory
2. Set `--lua-plugins.enabled` to `true`
3. Specify the directory with your plugins using `--lua-plugins.plugins-dir=/path/to/plugins`
4. Optionally, specify which plugins to enable with `--lua-plugins.enabled-plugins=plugin1,plugin2`
5. Optionally, enable dynamic reloading with `--lua-plugins.dynamic-reload` to automatically reload plugins when they change

Each Lua plugin must define a `check` function that takes a request object and returns a boolean (is it spam), a string (details), and an optional third boolean (approve this message):

```lua
local approved_user_ids = {
    -- Add Telegram user IDs that may approve the current message:
    -- ["123456789"] = true,
}

function check(request)
    -- request contains: msg, user_id, user_name, first_name, last_name, is_premium, meta
    -- meta contains: images, links, mentions, has_video, has_audio, has_forward, has_keyboard, has_giveaway, has_contact, has_document, has_sticker, has_external_reply, message_id

    if string.match(request.msg, "some pattern") then
        return true, "matched suspicious pattern"
    end

    local approve = approved_user_ids[request.user_id] == true
    return false, "message looks clean", approve
end
```

The third return is backward compatible. Missing, `nil`, and boolean `false` mean no approval. Only an exact boolean `true` is accepted. Other types are ignored and logged once per plugin and type. A plugin error never approves a message, and `true` cannot approve a result where the same plugin returned spam.

Approval clears soft spam results from the current `Detector.Check` call. When at least one plugin approves and a soft check reports spam, the detector returns ham, skips LLM checks, and adds one `lua-approve` row naming the approving plugins. Soft checks include duplicate detection, stop words, emoji, meta checks, Lua checks, CAS, multi-language text, abnormal spacing, similarity, and the classifier. Short-message-flood and prohibited-language checks return before Lua plugins run and cannot be cleared this way.

A cleared short message follows the existing short-message rule: it does not enter ham history or count toward user graduation. A cleared normal-length message follows the ordinary ham path and enters the bounded ham history. It also counts toward configured user graduation unless the request is check-only. With the default `--first-messages-count=1`, one cleared normal-length message graduates the sender, so later messages skip content analysis under the existing graduation rules. When LLM history is enabled, that message can be included as context in later LLM checks, including checks for other users.

**Checking new members on join.** A plugin can also define an optional `check_join` function. It runs when a member joins the monitored group, before the member posts anything, so it can act on accounts whose only payload is the display name:

```lua
function check_join(request)
    -- request contains: user_id, user_name, first_name, last_name, is_premium (no msg, no meta)
    local name = to_lower(request.first_name .. " " .. request.last_name)
    if contains_any(name, {"shop", "24/7"}) then
        return true, "suspicious display name"
    end
    return false, "name looks clean"
end
```

- `check_join` returns the same values as `check`: is spam and details. A third return value is ignored, because there is no message to approve on join.
- Only `check_join` decides on a join. `check` and the other spam checks do not run. A plugin without `check_join` takes no part, and a missing function, a `check_join` that is not a function, or a Lua error never bans.
- The same plugins are used as for `check`: those in `--lua-plugins.enabled-plugins`, or all loaded plugins when the list is empty. Each plugin's own `check_join` is called.
- All plugins share one Lua state, so `check_join` is a global name that the next loaded plugin resets. Do not call `check_join` by name from your `check`: it may be `nil` or belong to another plugin. To share a rule between the two, put it in a `local function` and call that from both.
- The check runs for every member listed in the join service message (`new_chat_members`), including members added by someone else, and only in the monitored group. The bot itself, superusers and approved users are skipped. Unban adds the user to the approved list, so a user banned by mistake is not banned again on rejoin.
- A flagged member is banned like a reaction spammer: dry, training and soft-ban modes apply, and the admin chat gets a notification such as `permanently banned @user (123) on join by lua-names` with the `change ban` and `info` buttons. Unbanning from it does not add any text to ham samples.
- Join message cleanup (`--delete.join-messages`, `--suppress-join-message`) works as before, and the check runs whether these are on or off.
- With `--lua-plugins.dynamic-reload`, editing a plugin adds, replaces or removes its `check_join`. This applies to plugins loaded at startup; a new plugin file needs a restart, the same as for `check`.

There are no extra settings: defining `check_join` in an enabled plugin turns the check on.

**Available libraries.** Plugins get the base library without `dofile`, `loadfile`, `module` and `require`, the `string`, `table`, `math` and `coroutine` libraries, and an `os` table with only `clock`, `date`, `difftime` and `time`. Environment variables, files and commands are off: `io`, `package`, `debug` and the other `os` functions are `nil`, so a plugin can test for them, for example with `if os.getenv then`. The `http_request` helper is still available, so this limits what a plugin can reach on the host; it does not make an untrusted plugin safe to run. For plugins that need the full libraries, `--lua-plugins.unrestricted` (`$LUA_PLUGINS_UNRESTRICTED`) turns the restriction off. It is set only on the command line or in the environment, never in the web settings.

A plugin that fails to load, for example because it calls a removed function at the top level, is skipped with a warning and the other plugins load. An enabled plugin that isn't loaded is skipped the same way. A skipped plugin needs a restart once it is fixed, also with `--lua-plugins.dynamic-reload`. A plugin that fails while checking a message or a join is logged once as a warning, and that check counts as not spam.

Several helper functions are provided to Lua scripts:
- `count_substring(text, substr)` - Counts occurrences of a substring
- `match_regex(text, pattern)` - Checks if text matches a regex pattern
- `contains_any(text, substrings)` - Checks if text contains any of the given substrings
- `to_lower(text)` - Converts text to lowercase
- `to_upper(text)` - Converts text to uppercase
- `trim(text)` - Removes whitespace from both ends
- `split(text, separator)` - Splits text by separator
- `join(separator, strings)` - Joins strings with a separator
- `starts_with(text, prefix)` - Checks if text starts with prefix
- `ends_with(text, suffix)` - Checks if text ends with suffix

Example plugins are available in the [_examples/lua_plugins](https://github.com/umputun/tg-spam/tree/master/_examples/lua_plugins) directory.

### Logging

The default logging prints spam reports to the console (stdout). The bot can log all the spam messages to the file as well. To enable this feature, set `--logger.enabled, [$LOGGER_ENABLED]` to `true`. By default, the bot will log to the file `tg-spam.log` in the current directory. To change the location, set `--logger.file, [$LOGGER_FILE]` to the desired location. The bot will rotate the log file when it reaches the size specified in `--logger.max-size, [$LOGGER_MAX_SIZE]` (default is 100M). The bot will keep up to `--logger.max-backups, [$LOGGER_MAX_BACKUPS]` (default is 10) of the old, compressed log files.

### Using a proxy

For networks where access to `api.telegram.org` is blocked, `tg-spam` honours the standard Go proxy environment variables out of the box. No flag or code change is required.

Set one of `HTTPS_PROXY` / `HTTP_PROXY` (and optionally `NO_PROXY`) in the bot's environment or docker-compose file. Supported proxy schemes are `http`, `https`, `socks5`, and `socks5h`:

```
HTTPS_PROXY=http://user:pass@proxy.example.com:8080
# or
HTTPS_PROXY=socks5://user:pass@proxy.example.com:1080
```

The same variables also control traffic to any other HTTPS endpoint the bot talks to (OpenAI, Gemini, remote sample repositories, etc.), so `NO_PROXY` can be used to carve out exceptions.

### Automatic backup on version upgrade

`tg-spam` includes an automatic backup mechanism that triggers when a version upgrade is detected. This feature helps protect against potential data loss or corruption that could occur during version upgrades, particularly when database schema changes are involved. If you need to rollback to a previous version, having these backups ensures you can restore your data to a compatible state.

When enabled (enabled by default), the system:
- Creates a backup of the database file before any version-related changes
- Names the backup with a timestamp suffix for easy identification (e.g., tg-spam.db.v1_2_3-77e0bfd-20250107T23:17:34)
- Maintains only the specified number of most recent backups to avoid excessive disk usage
- Removes older backups automatically based on either file name's timestamp of file creation time

This feature can be controlled with a parameter `--max-backups env:"MAX_BACKUPS"` (default:10). 
To disable automatic backups, set it to `0`.

## Setting up the telegram bot

#### Getting the token

To get a token, talk to [BotFather](https://core.telegram.org/bots#6-botfather). All you need is to send `/newbot` command and choose the name for your bot (it must end in `bot`). That is it, and you got a token which you'll need to write down into remark42 configuration as `TELEGRAM_TOKEN`.

_Example of such a "talk"_:

```
Umputun:
/newbot

BotFather:
Alright, a new bot. How are we going to call it? Please choose a name for your bot.

Umputun:
example_comments

BotFather:
Good. Now let's choose a username for your bot. It must end in `bot`. Like this, for example: TetrisBot or tetris_bot.

Umputun:
example_comments_bot

BotFather:
Done! Congratulations on your new bot. You will find it at t.me/example_comments_bot. You can now add a description, about section and profile picture for your bot, see /help for a list of commands. By the way, when you've finished creating your cool bot, ping our Bot Support if you want a better username for it. Just make sure the bot is fully operational before you do this.

Use this token to access the HTTP API:
12345678:xy778Iltzsdr45tg
```

#### Disabling privacy mode

In some cases, for example, for private groups, bot has to have privacy mode disabled. In order to do that user need to send [BotFather](https://core.telegram.org/bots#6-botfather) the command `/setprivacy` and choose needed bot. Then choose `Disable`. Example of such conversation:

```
Umputun:
/setprivacy

BotFather:
Choose a bot to change group messages settings.

Umputun:
example_comments_bot

BotFather:
'Enable' - your bot will only receive messages that either start with the '/' symbol or mention the bot by username.
'Disable' - your bot will receive all messages that people send to groups.
Current status is: DISABLED

Umputun:
Disable

BotFather:
Success! The new status is: DISABLED. /help
```

**Important:** the privacy has to be disabled _before_ bot is added to the group. If it was done after, user should remove bot from the group and add again.


## All Application Options

```
      --instance-id=                    instance id (default: tg-spam) [$INSTANCE_ID]
      --db=                             database URL, if empty uses sqlite (default: tg-spam.db) [$DB]
      --confdb                          load configuration from database [$CONFDB]
      --confdb-encrypt-key=             encryption key for sensitive config values in database [$CONFDB_ENCRYPT_KEY]
      --admin.group=                    admin group name, or channel id [$ADMIN_GROUP]
      --disable-admin-spam-forward      disable handling messages forwarded to admin group as spam [$DISABLE_ADMIN_SPAM_FORWARD]
      --admin.no-links                  show spam text in admin chat reports without clickable links [$ADMIN_NO_LINKS]
      --testing-id=                     testing ids, allow bot to reply to them [$TESTING_ID]
      --history-duration=               history duration (default: 24h) [$HISTORY_DURATION]
      --history-min-size=               history minimal size to keep (default: 1000) [$HISTORY_MIN_SIZE]
      --storage-timeout=                storage timeout (default: 0s) [$STORAGE_TIMEOUT]
      --super=                          super-users [$SUPER_USER]
      --no-spam-reply                   do not reply to spam messages [$NO_SPAM_REPLY]
      --suppress-join-message           delete join message if user is kicked out [$SUPPRESS_JOIN_MESSAGE]
      --similarity-threshold=           spam threshold (default: 0.5) [$SIMILARITY_THRESHOLD]
      --min-msg-len=                    min message length to check (default: 50) [$MIN_MSG_LEN]
      --max-short-msg-count=            ban unapproved user after N short messages without graduation (0 disables) (default: 0) [$MAX_SHORT_MSG_COUNT]
      --max-emoji=                      max emoji count in message, -1 to disable check (default: 2) [$MAX_EMOJI]
      --min-probability=                min spam probability percent to ban (default: 50) [$MIN_PROBABILITY]
      --multi-lang=                     number of words in different languages to consider as spam (default: 0) [$MULTI_LANG]
      --prohibited-langs=               comma-separated prohibited languages or scripts, e.g. chinese,cyrillic (empty disables) [$PROHIBITED_LANGS]
      --prohibited-langs-min=           min prohibited-script letters in a message to consider as spam (default: 3) [$PROHIBITED_LANGS_MIN]
      --paranoid                        paranoid mode, check all messages [$PARANOID]
      --first-messages-count=           number of first messages to check (default: 1) [$FIRST_MESSAGES_COUNT]
      --aggressive-cleanup              delete all messages from user when banned via /spam command [$AGGRESSIVE_CLEANUP]
      --aggressive-cleanup-limit=       max messages to delete in aggressive cleanup mode (default: 100) [$AGGRESSIVE_CLEANUP_LIMIT]
      --training                        training mode, passive spam detection only [$TRAINING]
      --soft-ban                        soft ban mode, restrict user actions but not ban [$SOFT_BAN]
      --history-size=                   history size (default: 100) [$LAST_MSGS_HISTORY_SIZE]
      --convert=[only|enabled|disabled] convert mode for txt samples and other storage files to DB (default: enabled) [$CONVERT]
      --max-backups=                    maximum number of backups to keep, set 0 to disable (default: 10) [$MAX_BACKUPS]
      --dry                             dry mode, no bans [$DRY]
      --dbg                             debug mode [$DEBUG]
      --tg-dbg                          telegram debug mode [$TG_DEBUG]

delete:
      --delete.join-messages            delete join messages immediately [$DELETE_JOIN_MESSAGES]
      --delete.leave-messages           delete leave messages immediately [$DELETE_LEAVE_MESSAGES]

telegram:
      --telegram.token=                 telegram bot token [$TELEGRAM_TOKEN]
      --telegram.group=                 group name/id [$TELEGRAM_GROUP]
      --telegram.timeout=               http client timeout for telegram (default: 30s) [$TELEGRAM_TIMEOUT]
      --telegram.idle=                  idle duration (default: 30s) [$TELEGRAM_IDLE]

logger:
      --logger.enabled                  enable spam rotated logs [$LOGGER_ENABLED]
      --logger.file=                    location of spam log (default: tg-spam.log) [$LOGGER_FILE]
      --logger.max-size=                maximum size before it gets rotated (default: 100M) [$LOGGER_MAX_SIZE]
      --logger.max-backups=             maximum number of old log files to retain (default: 10) [$LOGGER_MAX_BACKUPS]

cas:
      --cas.api=                        CAS API (default: https://api.cas.chat) [$CAS_API]
      --cas.token=                      CAS API token (Combot API key), disabled if not set [$CAS_TOKEN]
      --cas.timeout=                    CAS timeout (default: 5s) [$CAS_TIMEOUT]
      --cas.user-agent=                 User-Agent header for CAS API requests [$CAS_USER_AGENT]

meta:
      --meta.links-limit=               max links in message, disabled by default (default: -1) [$META_LINKS_LIMIT]
      --meta.mentions-limit=            max mentions in message, disabled by default (default: -1) [$META_MENTIONS_LIMIT]
      --meta.image-only                 enable image only check [$META_IMAGE_ONLY]
      --meta.image-text-len=            min text length for image messages, 0 uses min-msg-len (default: 0) [$META_IMAGE_TEXT_LEN]
      --meta.links-only                 enable links only check [$META_LINKS_ONLY]
      --meta.mention-only               enable mention only check [$META_MENTION_ONLY]
      --meta.video-only                 enable video only check [$META_VIDEO_ONLY]
      --meta.document-only              enable document only check [$META_DOCUMENT_ONLY]
      --meta.audio-only                 enable audio only check [$META_AUDIO_ONLY]
      --meta.contact-only               enable contact only check [$META_CONTACT_ONLY]
      --meta.forward                    enable forward check [$META_FORWARD]
      --meta.keyboard                   enable keyboard check [$META_KEYBOARD]
      --meta.username-symbols=          prohibited symbols in username, disabled by default [$META_USERNAME_SYMBOLS]
      --meta.giveaway                   enable giveaway check [$META_GIVEAWAY]
      --meta.external-reply             enable external reply check [$META_EXTERNAL_REPLY]
      --meta.sticker                    enable sticker check [$META_STICKER]

openai:
      --openai.token=                   openai token, disabled if neither token nor apibase is set [$OPENAI_TOKEN]
      --openai.apibase=                 custom openai API base, default is https://api.openai.com/v1 [$OPENAI_API_BASE]
      --openai.veto                     veto mode, confirm detected spam [$OPENAI_VETO]
      --openai.prompt=                  openai system prompt, if empty uses builtin default [$OPENAI_PROMPT]
      --openai.custom-prompt=           additional custom prompts for specific spam patterns [$OPENAI_CUSTOM_PROMPT]
      --openai.model=                   openai model (default: gpt-4o-mini) [$OPENAI_MODEL]
      --openai.max-tokens-response=     openai max tokens in response (default: 1024) [$OPENAI_MAX_TOKENS_RESPONSE]
      --openai.max-tokens-request=      openai max tokens in request (default: 2048) [$OPENAI_MAX_TOKENS_REQUEST]
      --openai.max-symbols-request=     openai max symbols in request, failback if tokenizer failed (default: 16000) [$OPENAI_MAX_SYMBOLS_REQUEST]
      --openai.retry-count=             openai retry count (default: 1) [$OPENAI_RETRY_COUNT]
      --openai.history-size=            openai history size (default: 0) [$OPENAI_HISTORY_SIZE]
      --openai.reasoning-effort=[none|off|low|medium|high] reasoning effort for thinking models, none leaves the model default, off disables thinking (default: none) [$OPENAI_REASONING_EFFORT]
      --openai.check-short-messages     check messages shorter than min-msg-len with OpenAI [$OPENAI_CHECK_SHORT_MESSAGES]

gemini:
      --gemini.token=                   gemini token, disabled if not set [$GEMINI_TOKEN]
      --gemini.veto                     veto mode, confirm detected spam [$GEMINI_VETO]
      --gemini.prompt=                  gemini system prompt, if empty uses builtin default [$GEMINI_PROMPT]
      --gemini.custom-prompt=           additional custom prompts for specific spam patterns [$GEMINI_CUSTOM_PROMPT]
      --gemini.model=                   gemini model (default: gemma-4-31b-it) [$GEMINI_MODEL]
      --gemini.max-tokens-response=     gemini max tokens in response (default: 1024) [$GEMINI_MAX_TOKENS_RESPONSE]
      --gemini.max-symbols-request=     gemini max symbols in request (default: 8192) [$GEMINI_MAX_SYMBOLS_REQUEST]
      --gemini.retry-count=             gemini retry count (default: 1) [$GEMINI_RETRY_COUNT]
      --gemini.history-size=            gemini history size (default: 0) [$GEMINI_HISTORY_SIZE]
      --gemini.check-short-messages     check messages shorter than min-msg-len with Gemini [$GEMINI_CHECK_SHORT_MESSAGES]

jev:
      --jev.token=                      jev token, disabled if not set [$JEV_TOKEN]
      --jev.apibase=                    custom jev API base [$JEV_API_BASE]
      --jev.veto                        veto mode, confirm detected spam [$JEV_VETO]
      --jev.model=                      jev model, pinned version not an alias (default: jev-1.13.0) [$JEV_MODEL]
      --jev.question=                   jev spam question (default: Is `message`, posted in a public Telegram group chat, spam?) [$JEV_QUESTION]
      --jev.criteria-spam=              jev criteria for spam (default: It promotes, advertises, or offers paid services, paid subscriptions, paid content, donations, crypto wallets, paid promotion of content or accounts, job recruitment, hiring, looking for employees, unsolicited job postings, easy money offers, work-from-home offers with specific payment amounts, VPN promotion, or invitations to join Telegram bots or channels for earnings.) [$JEV_CRITERIA_SPAM]
      --jev.criteria-ham=               jev criteria for ham (default: Ordinary conversation between chat members. Casual discussion or mentioning prices of well-known services and products such as GitHub Copilot, ChatGPT Plus, cloud providers or software tools is NOT spam. Off-topic banter, rudeness, profanity, questions, and links shared as part of a conversation are NOT spam. Only direct selling, promoting, or advertising counts as spam.) [$JEV_CRITERIA_HAM]
      --jev.threshold=                  spam probability at or above this is spam (default: 0.30) [$JEV_THRESHOLD]
      --jev.max-symbols-request=        jev max symbols in request (default: 6000) [$JEV_MAX_SYMBOLS_REQUEST]
      --jev.retry-count=                jev retry count (default: 1) [$JEV_RETRY_COUNT]
      --jev.history-size=               jev history size (default: 0) [$JEV_HISTORY_SIZE]
      --jev.check-short-messages        check messages shorter than min-msg-len with jev [$JEV_CHECK_SHORT_MESSAGES]
      --jev.gibberish-threshold=        gibberish probability at or above this is spam, 0 disables (default: 0) [$JEV_GIBBERISH_THRESHOLD]

llm:
      --llm.consensus=[any|all]         how eligible LLMs flip the base decision (default: any) [$LLM_CONSENSUS]
      --llm.request-timeout=            timeout for individual LLM requests (default: 30s) [$LLM_REQUEST_TIMEOUT]

lua-plugins:
      --lua-plugins.enabled             enable Lua plugins [$LUA_PLUGINS_ENABLED]
      --lua-plugins.plugins-dir=        directory with Lua plugins [$LUA_PLUGINS_PLUGINS_DIR]
      --lua-plugins.enabled-plugins=    list of enabled plugins (by name, without .lua extension) [$LUA_PLUGINS_ENABLED_PLUGINS]
      --lua-plugins.dynamic-reload      dynamically reload plugins when they change [$LUA_PLUGINS_DYNAMIC_RELOAD]
      --lua-plugins.unrestricted        give plugins every Lua library, os and io included [$LUA_PLUGINS_UNRESTRICTED]

space:
      --space.enabled                   enable abnormal words check [$SPACE_ENABLED]
      --space.ratio=                    the ratio of spaces to all characters in the message (default: 0.3) [$SPACE_RATIO]
      --space.short-ratio=              the ratio of short words to all words in the message (default: 0.7) [$SPACE_SHORT_RATIO]
      --space.short-word=               the length of the word to be considered short (default: 3) [$SPACE_SHORT_WORD]
      --space.min-words=                the minimum number of words in the message to check (default: 5) [$SPACE_MIN_WORDS]

duplicates:
      --duplicates.threshold=           duplicate messages to trigger spam (0=disabled) (default: 0) [$DUPLICATES_THRESHOLD]
      --duplicates.window=              time window for duplicate detection (default: 1h) [$DUPLICATES_WINDOW]

reactions:
      --reactions.max-reactions=        max reactions per user in window to trigger spam ban (0=disabled) (default: 0) [$REACTIONS_MAX_REACTIONS]
      --reactions.window=               time window for reaction spam detection (default: 1h) [$REACTIONS_WINDOW]

report:
      --report.enabled                  enable user spam reporting [$REPORT_ENABLED]
      --report.threshold=               number of reports to trigger admin notification (default: 2) [$REPORT_THRESHOLD]
      --report.auto-ban-threshold=      auto-ban after N reports (0=disabled, must be >= threshold) [$REPORT_AUTO_BAN_THRESHOLD]
      --report.rate-limit=              max reports per user per period (default: 10) [$REPORT_RATE_LIMIT]
      --report.rate-period=             rate limit time period (default: 1h) [$REPORT_RATE_PERIOD]

warn:
      --warn.threshold=                 auto-ban after N warns within window (0=disabled) (default: 0) [$WARN_THRESHOLD]
      --warn.window=                    sliding window for counting warns (default: 720h) [$WARN_WINDOW]

files:
      --files.samples=                  samples data path, defaults to dynamic data path [$FILES_SAMPLES]
      --files.dynamic=                  dynamic data path (default: data) [$FILES_DYNAMIC]
      --files.watch-interval=           watch interval for dynamic files, deprecated (default: 5s) [$FILES_WATCH_INTERVAL]

message:
      --message.startup=                startup message [$MESSAGE_STARTUP]
      --message.spam=                   spam message (default: this is spam) [$MESSAGE_SPAM]
      --message.dry=                    spam dry message (default: this is spam (dry mode)) [$MESSAGE_DRY]
      --message.warn=                   warning message (default: You've violated our rules and this is your first and last warning. Further violations will lead to permanent access denial. Stay compliant or face the consequences!) [$MESSAGE_WARN]
      --message.unban=                  message sent in the chat to the unbanned user [$MESSAGE_UNBAN]
      --message.username-label=         used in public messages when bot fails to extract username to mention (default: User) [$MESSAGE_USERNAME_LABEL]

server:
      --server.enabled                  enable web server [$SERVER_ENABLED]
      --server.listen=                  listen address (default: :8080) [$SERVER_LISTEN]
      --server.auth=                    basic auth password (default: auto) [$SERVER_AUTH]
      --server.auth-hash=               basic auth password hash [$SERVER_AUTH_HASH]

Help Options:
  -h, --help                            Show this help message

Available commands:
  save-config  Save current configuration to database
```

### Application Options in details

- `super` defines the list of privileged users, can be repeated multiple times or provide as a comma-separated list in the environment. Those users are immune to spam detection and can also unban other users. All the admins of the group are privileged by default. Additionally, anonymous admin posts (when admins post "as the group" itself) are automatically excluded from spam checks. If the group is linked to a channel (i.e. it is a discussion group), the linked channel is also treated as a superuser and its messages skip spam checking. This is resolved automatically at startup and requires no extra configuration.
- `no-spam-reply` - if set to `true`, the bot will not reply to spam messages. By default, the bot will reply to spam messages with the text `this is spam` and `this is spam (dry mode)` for dry mode. In non-dry mode, the bot will delete the spam message and ban the user permanently with no reply to the group.
- `history-duration` defines how long to keep the message in the internal cache. If the message is older than this value, it will be removed from the cache. The default value is 24 hours. The cache is used to match the original message with the forwarded one. See [Updating spam and ham samples dynamically](#updating-spam-and-ham-samples-dynamically) section for more details.
- `history-min-size` defines the minimal number of messages to keep in the internal cache. If the number of messages is greater than this value, and the `history-duration` exceeded, the oldest messages will be removed from the cache.
- `suppress-join-message` - if set to `true`, the bot will delete the join message from the group if the user is kicked out (for detected spammers only). This tracks join messages in the locator and removes them when a user is banned. This is useful to keep the group clean after removing spammers.
- `delete.join-messages` - if set to `true`, the bot will immediately delete all join messages ("User joined the group"). This keeps the chat clean by preventing join message clutter, regardless of whether users turn out to be spammers. Can be used together with `suppress-join-message` for maximum cleanup.
- `delete.leave-messages` - if set to `true`, the bot will immediately delete all leave messages ("User left the group" or "User was removed"). This keeps the chat clean by preventing leave message clutter.
- `--testing-id` - this is needed to debug things if something unusual is going on. All it does is adding any chat ID to the list of chats bots will listen to. This is useful for debugging purposes only, but should not be used in production. A ban in a testing chat is reported to the admin chat without the unban and info buttons, since those act on the main group; unban the user in the testing chat itself.
- `--paranoid` - if set to `true`, the bot will check all the messages for spam, not just the first one. This is useful for testing and training purposes.
- `--first-messages-count` - defines how many messages to check for spam. By default, the bot checks only the first message from a given user. However, in some cases, it is useful to check more than one message. For example, if the observed spam starts with a few non-spam messages, the bot will not be able to detect it. Setting this parameter to a higher value will allow the bot to detect such spam. Note: this parameter is ignored if `--paranoid` mode is enabled. Also note that only messages meeting the minimum length requirement (`--min-msg-len`) count towards this limit, preventing users from bypassing detection by sending multiple short messages.
- `--training` - if set, the bot will not ban users and delete messages but will learn from them. This is useful for training purposes.
- `--soft-ban` - if set, the bot will restrict user actions but won't ban. This is useful for chats where the false-positive is hard or costly to recover from. With soft ban, the user won't be removed from the chat but will be restricted in actions. Practically, it means the user won't be able to send messages, but the recovery is easy - just unban the user, and they won't need to rejoin the chat.
- `--message.unban` - if set, the bot will send a message with the set content to the group chat when the unban is triggered from the admin chat. The bot sends this message only when a user is unbanned, which means no message is sent on channel unbans. This setting is especially useful in the soft-ban mode because the message mentions the concerned user who is never expelled from the group and, thus, is able to see mention notifications there. In the hard-ban mode the banned user doesn't see any notifications since he is not a member of the group anymore; such user sees the message only after rejoining the group. Note that sometimes the bot fails to extract usernames, so use the `--message.username-label` option to define an address suitable for all users in your language (`User` by default). The bot does not send unban messages when it is in dry or training modes.
- `--disable-admin-spam-forward` - if set to `true`, the bot will not treat messages forwarded to the admin chat as spam.
- `--admin.no-links` - if set to `true`, the spam text and spam check details in admin chat reports are shown as a code block, so their links are not clickable. See the [Admin chat/group](#admin-chatgroup) section.
- `--dry` - if set to `true`, the bot will not ban users and delete messages. This is useful for testing purposes.
- `--dbg` - if set to `true`, the bot will print debug information to the console.
- `--tg-dbg` - if set to `true`, the bot will print debug information from the telegram library to the console.

## English samples

The preset samples are mostly in Russian. The `data/en` directory holds an English set instead: 592 ham and 448 spam samples, plus copies of the preset excluded tokens and stop words. To use it, set `--files.samples=` (`$FILES_SAMPLES`) to a copy of that directory. In Docker, use `/srv/data/en` in the mounted data directory: the entrypoint creates it on a fresh volume, and an existing installation needs it copied once with `cp -r /srv/preset/en /srv/data/` inside the container. Do not point it at `/srv/preset/en` in the image, since the import would then repeat every time the container is recreated.

When the bot finds the files there, it imports them into the database. The English samples replace the preset samples, and samples added by admins stay, except one with the same text as an imported sample, which takes the imported type. The excluded tokens and stop words replace all existing ones, including any added by admins. The bot renames each file to `*.loaded` after the import, so the import runs once for each copy. Copying the excluded tokens and stop words into that directory again does not reset them while the copy is identical to the `*.loaded` file there and the database has entries of that type (see [Migration Process](#migration-process)); delete the `*.loaded` files first to force it.

Sources and licence of the set are in [data/en/README.md](data/en/README.md).

## Running the bot with an empty set of samples

The provided preset set of samples is just an example collected by the bot author. It is not enough to detect all the spam, in all groups and all languages. However, the bot is designed to learn on the fly, so it is possible to start with an empty set of samples and let the bot learn from the spam detected by humans.

To do so, several conditions must be met:

- For first-time setup, specify `--files.dynamic [$FILES_DYNAMIC]` parameter pointing to the directory with your data files. The `--files.samples [$FILES_SAMPLES]` parameter defaults to the same path and usually doesn't need to be set separately
- For custom database storage, set `--db` to your database URL
- Admin chat should be enabled, see [Admin chat/group](#admin-chatgroup) section above
- Admin name(s) should be set with `--super [$SUPER_USER]` parameter

After that, the moment admin run into a spam message, they could forward it to the tg-spam bot. The bot will add this message to the spam samples, ban the user and attempt to delete the original message. If the bot can't locate the original message (e.g. after a restart), it will still ban the user when possible and warn the admin to delete the message manually. By doing so, the bot will learn new spam patterns on the fly and eventually will be able to detect spam without admin help. Note: the only thing admin should do is to forward the message to the bot, no need to add any text or comments, or remove/ban the original spammer. The bot will do all the work.

### Training the bot on a live system safely

In case if such an active training on a live system is not possible, the bot can be trained without banning user and deleting messages automatically. Setting `--training ` parameter will disable banning and deleting messages by bot right away, but the rest of the functionality will be the same. This is useful for testing and training purposes as bot can be trained on false-positive samples, by unbanning them in the admin chat as well as with false-negative samples by forwarding them to the bot. Alternatively, admin can reply to the spam message with the text `spam` or `/spam` to mark it as spam.

In this mode admin can ban users manually from the bot's ban notification in the admin chat: press "⛔︎ change ban", then "Confirm ban". This does not extend to user reports: **Approve Ban** on a report does not ban anyone in training mode. This allows running the bot as a post-moderation tool and training it on the fly.

Pls note: Missed spam messages forwarded to the admin chat will be banned and removed from the primary chat group when possible. If the lookup finds no match (e.g. after a bot restart), the bot will still ban the user when the sender's identity is available via Telegram's forward origin, and warn the admin to delete the original message manually.

## Running with webapi server

The bot can be run with a webapi server. This is useful for integration with other tools. The server is disabled by default, to enable it pass `--server.enabled [$SERVER_ENABLED]`. The server will listen on the port specified by `--server.listen [$SERVER_LISTEN]` parameter (default is `:8080`).

By default, the server is protected by basic auth with user `tg-spam` and randomly generated password. This password is printed to the console on startup. If user wants to set a custom auth password, it can be done with `--server.auth [$SERVER_AUTH]` parameter. Setting it to empty string will disable basic auth protection. 

For better security, it is possible to set the password hash instead, with `--server.auth-hash [$SERVER_AUTH_HASH]` parameter. Setting `--server.auth-hash` alone is sufficient — when a hash is provided, no random password is generated regardless of `--server.auth`, and only hash-based auth is enforced. The hash should be generated with any command what can make bcrypt hash. For example, the following command will generate a hash for the password `your_password`: `htpasswd -n -B -b tg-spam your_password | cut -d':' -f2`

alternatively, it is possible to use one of the following commands to generate the hash:
```
htpasswd -bnBC 10 "" your_password | tr -d ':\n'
mkpasswd --method=bcrypt your_password
openssl passwd -apr1 your_password

```

In case if both `--server.auth` and `--server.auth-hash` are set, the hash will be used.

In `--confdb` mode, if the server is enabled but the database has no stored auth hash AND the operator did not pass any `--server.auth*` flag on the CLI, a random password is generated automatically and logged at startup (the same behavior as the default legacy mode). The automatic fallback never overrides an explicit `--server.auth=` (empty) intent — passing an empty `--server.auth` deliberately leaves the UI unauthenticated.

It is truly a **bad idea** to run the server without basic auth protection, as it allows adding/removing users and updating spam samples to anyone who knows the endpoint. The only reason to run it without protection is inside the trusted network or for testing purposes.  Exposing the server directly to the internet is not recommended either, as basic auth is not secure enough if used without SSL. It is better to use a reverse proxy with TLS termination in front of the server.

**endpoints:**

- `GET /ping` - returns `pong` if the server is running

- `POST /check` - return spam check result for the message passed in the body. The body should be a json object with the following fields:
  - `msg` - message text
  - `user_id` - user id
  - `user_name` - username

  The response is sent after all checks finish, LLM checks included, so set the client timeout accordingly. The server drops the connection without a response if a check takes longer than 75 seconds.

- `GET /check/{user_id}` - returns status and optional details about detected spammer by user ID.
  - Response format:
    ```json
    {
      "status": "ham" or "spam",
      "checks": {  // optional, present only if status is "spam"
        "user_id": 123,
        "user_name": "spam_user",
        "text": "spam text",
        "checks": [{"name": "check name is here", "spam": true, "details": "detected because of something"}]
      }
    }
    ```
  - Status codes:
    - `200` - successful response with status and optional details
    - `400` - invalid user_id format
    - `500` - internal server error during check
  
- `POST /update/spam` - update spam samples with the message passed in the body. The body should be a json object with the following fields:
  - `msg` - spam text

- `POST /update/ham` - update ham samples with the message passed in the body. The body should be a json object with the following fields:
  - `msg` - ham text

- `POST /delete/spam` - delete spam samples with the message passed in the body. The body should be a json object with the following fields:
  - `msg` - spam text

- `POST /delete/ham` - delete ham samples with the message passed in the body. The body should be a json object with the following fields:
  - `msg` - ham text

- `POST /users/add` - add user to the list of approved users. The body should be a json object with the following fields:
  - `user_id` -  user id to add
  - `user_name` - username, used for user_id lookup if user_id is not set


- `POST /users/delete` - remove user from the list of approved users. The body should be a json object with the following fields:
  - `user_id` -  user id to add
  - `user_name` - username, used for user_id lookup if user_id is not set

- `GET /users` - get the list of approved users. The response is a json object with the following fields:
  - `user_ids` - array of user ids

- `GET /samples` - get the list of spam and ham samples. The response is a json object with the following fields:
  - `spam` - array of spam samples
  - `ham` - array of ham samples

- `PUT /samples` - reload dynamic samples

- `GET /settings` - return the current settings of the bot

- `GET /dm-users` - get the list of recent DM users (users who sent direct messages to the bot). Returns JSON with user ID, username, display name and timestamp.

_for the real examples of http requests see [webapp.rest](https://github.com/umputun/tg-spam/blob/master/webapp.rest) file._

**how it works**

The server is using the same spam detection logic as the bot itself. It is using the same set of samples and the same set of parameters. The only difference is that the server is not banning users and deleting messages. It also doesn't assume any particular flow user should follow. For example, the `/check` api call doesn't update dynamic spam/ham samples automatically.

However, if users want to update spam/ham dynamic samples, they should call the corresponding endpoint `/update/<spam|ham>`. On the other hand, updating the approved users list is a part of the `/check` api call, so user doesn't need to call it separately. In case if the list of approved users should be managed by the client application, it is possible to call `/users` endpoints directly.

Generally, this is a very basic server, but should be sufficient for most use cases. If a user needs more functionality, it is possible to run the bot [as a library](#using-tg-spam-as-a-library) and implement custom logic on top of it.

See also [examples](https://github.com/umputun/tg-spam/tree/master/_examples/) for small but complete applications using the bot as a library.

### WEB UI

If webapi server enabled (see [Running with webapi server](#running-with-webapi-server) section above), the bot will serve a simple web UI on the root path. The UI provides several management interfaces:

- **Message Checker**: Test messages for spam detection in real-time
- **Manage Samples**: Add, view, and delete spam/ham training samples
- **Dictionary Management**: Manage stop phrases (words that trigger spam detection) and ignored words (tokens excluded from analysis)
- **Manage Users**: View and control the approved users list
- **Settings / Bot Behaviour**: Configure bot parameters including super-users. The "Find Your User ID" section helps admins discover their Telegram user ID — send a direct message to the bot, click Refresh, and copy the ID.

All pages are protected by basic auth the same way as webapi server.


<details markdown>
  <summary>Screenshots</summary>

![msg-checker](https://github.com/umputun/tg-spam/raw/master/site/docs/msg-checker.png)

![manage-samples](https://github.com/umputun/tg-spam/raw/master/site/docs/manage-samples.png)

![manage-users](https://github.com/umputun/tg-spam/raw/master/site/docs/manage-users.png)
</details>

## Example of docker-compose.yml

This is an example of a docker-compose.yml file to run the bot. It is using the latest stable version of the bot from docker hub and running as the non-root user with uid:gid 1000:1000, which is also the image default. The host folders it mounts must be writable by that uid:gid, for example after `mkdir -p log/tg-spam var/tg-spam && sudo chown 1000:1000 log/tg-spam var/tg-spam` on Linux. The bot is using the host timezone and has a few super-users set. It is logging to the host directory `./log/tg-spam` and keeps all the dynamic data files in `./var/tg-spam`. The bot is using the admin chat and has a secret to protect generated links. It is also using the default set of samples and stop words.


```yaml
services:
  
  tg-spam:
    image: ghcr.io/umputun/tg-spam:latest
    hostname: tg-spam
    restart: always
    container_name: tg-spam
    user: "1000:1000" # image default; mounted host folders must be writable by 1000:1000
    logging: &default_logging
      driver: json-file
      options:
        max-size: "10m"
        max-file: "5"
    environment:
      - TZ=America/Chicago
      - TELEGRAM_TOKEN=ххххх
      - TELEGRAM_GROUP=example_chat # public group name to monitor and protect
      - ADMIN_GROUP=-1001234567890 # private supergroup id for admin spam-reports
      - LOGGER_ENABLED=true
      - LOGGER_FILE=/srv/log/tg-spam.log
      - LOGGER_MAX_SIZE=5M
      - FILES_DYNAMIC=/srv/var
      - NO_SPAM_REPLY=true
      - DEBUG=true
      - REPORT_ENABLED=true # enable user spam reporting
      - REPORT_THRESHOLD=2 # number of reports to trigger admin notification
      - REPORT_RATE_LIMIT=10 # max reports per user per period
      - REPORT_RATE_PERIOD=1h # rate limit time period
    volumes:
      - ./log/tg-spam:/srv/log
      - ./var/tg-spam:/srv/var
    command: --super=name1 --super=name2 --super=name3
```

## Updating spam and ham samples from remote git repository

A small utility and docker container provided to update spam and ham samples from a remote git repository. The utility is designed to be run either as a docker container or as a standalone script or as a part of a cron job. For more details see [updater/README.md](https://github.com/umputun/tg-spam/tree/master/updater/README.md).

It also has an example of [docker-compose.yml](https://github.com/umputun/tg-spam/tree/master/updater/docker-compose.yml) to run it as a container side-by-side with the bot.

## Running tg-spam for multiple groups

It is not possible to run the bot for multiple groups, as the bot is designed to work with a single group only. However, it is possible to run multiple instances of the bot with different tokens and different groups. Note: it has to have a token per bot, because TG doesn't allow using the same token for multiple bots at the same time, and such a reuse attempt will prevent the bot from working properly.

At the same time, multiple instances of the bot can share the same set of samples and dynamic data files. To do so, user should mount the same directory with samples and dynamic data files to all the instances of the bot.

> **Upgrade note for shared PostgreSQL databases:** the message locator tables (`messages`, `spam`) are keyed by `(instance-id, ...)` and are migrated to composite primary keys on first startup of an upgraded instance. While a shared database has instances on mixed versions, older binaries can fail their locator upserts against the migrated schema (the old single-column `ON CONFLICT` target no longer exists). Upgrade all instances sharing one database together.

## Using tg-spam as a library

The bot can be used as a library as well. To do so, import the `github.com/umputun/tg-spam/lib` package and create a new instance of the `Detector` struct. Then, call the `Check` method with the message and userID to check. The method will return `true` if the message is spam and `false` otherwise. In addition, the `Check` method will return the list of applied rules as well as the spam-related details.

For more details, see the docs on [pkg.go.dev](https://pkg.go.dev/github.com/umputun/tg-spam/lib)

Example:

```go
package main

import (
  "fmt"
  "io"
  "net/http"
  "strings"

  "github.com/umputun/tg-spam/lib/spamcheck"
  "github.com/umputun/tg-spam/lib/tgspam"
)

func main() {
  // Initialize a new Detector with a Config
  detector := tgspam.NewDetector(tgspam.Config{
    MaxAllowedEmoji:  5,
    MinMsgLen:        10,
    FirstMessageOnly: true,
    CasAPI:           "https://cas.example.com",
    CasToken:         "your-combot-api-key",
    HTTPClient:       &http.Client{},
  })

  // Load stop words
  stopWords := strings.NewReader("\"word1\"\n\"word2\"\n\"hello world\"\n\"some phrase\", \"another phrase\"")
  res, err := detector.LoadStopWords(stopWords)
  if err != nil {
    fmt.Println("Error loading stop words:", err)
    return
  }
  fmt.Println("Loaded", res.StopWords, "stop words")

  // Load spam and ham samples
  spamSamples := strings.NewReader("spam sample 1\nspam sample 2\nspam sample 3")
  hamSamples := strings.NewReader("ham sample 1\nham sample 2\nham sample 3")
  excludedTokens := strings.NewReader("\"the\", \"a\", \"an\"")
  res, err = detector.LoadSamples(excludedTokens, []io.Reader{spamSamples}, []io.Reader{hamSamples})
  if err != nil {
    fmt.Println("Error loading samples:", err)
    return
  }
  fmt.Println("Loaded", res.SpamSamples, "spam samples and", res.HamSamples, "ham samples")

  // check a message for spam
  isSpam, info := detector.Check(spamcheck.Request{Msg: "This is a test message", UserID: "user1", UserName: "John Doe"})
  if isSpam {
    fmt.Println("The message is spam, info:", info)
  } else {
    fmt.Println("The message is not spam, info:", info)
  }

}
```
