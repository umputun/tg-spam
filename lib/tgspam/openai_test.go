package tgspam

import (
	"cmp"
	"context"
	"testing"
	"unicode/utf8"

	"github.com/sashabaranov/go-openai"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/tg-spam/lib/spamcheck"
	"github.com/umputun/tg-spam/lib/tgspam/mocks"
)

func TestOpenAIChecker_Check(t *testing.T) {
	clientMock := &mocks.OpenAIClientMock{
		CreateChatCompletionFunc: func(contextMoqParam context.Context, chatCompletionRequest openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
			return openai.ChatCompletionResponse{
				Choices: []openai.ChatCompletionChoice{
					{
						Message: openai.ChatCompletionMessage{Content: ""},
					},
				},
			}, nil
		},
	}

	checker := newOpenAIChecker(clientMock, OpenAIConfig{
		MaxTokensResponse: 300,
		MaxTokensRequest:  3000,
		MaxSymbolsRequest: 12000,
		Model:             "gpt-4o-mini",
	})

	t.Run("spam response", func(t *testing.T) {
		clientMock.CreateChatCompletionFunc = func(
			contextMoqParam context.Context, chatCompletionRequest openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
			return openai.ChatCompletionResponse{
				Choices: []openai.ChatCompletionChoice{{
					Message: openai.ChatCompletionMessage{Content: `{"spam": true, "reason":"bad text", "confidence":100}`},
				}},
			}, nil
		}
		spam, details := checker.check(context.Background(), "some text", nil)
		t.Logf("spam: %v, details: %+v", spam, details)
		assert.True(t, spam)
		assert.Equal(t, "openai", details.Name)
		assert.Equal(t, "bad text, confidence: 100%", details.Details)
		assert.NoError(t, details.Error)
	})

	t.Run("not spam response", func(t *testing.T) {
		clientMock.CreateChatCompletionFunc = func(
			contextMoqParam context.Context, chatCompletionRequest openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
			return openai.ChatCompletionResponse{
				Choices: []openai.ChatCompletionChoice{{
					Message: openai.ChatCompletionMessage{Content: `{"spam": false, "reason":"good text", "confidence":99}`},
				}},
			}, nil
		}
		spam, details := checker.check(context.Background(), "some text", nil)
		t.Logf("spam: %v, details: %+v", spam, details)
		assert.False(t, spam)
		assert.Equal(t, "openai", details.Name)
		assert.Equal(t, "good text, confidence: 99%", details.Details)
		assert.NoError(t, details.Error)
	})

	t.Run("error response", func(t *testing.T) {
		clientMock.CreateChatCompletionFunc = func(
			contextMoqParam context.Context, chatCompletionRequest openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
			return openai.ChatCompletionResponse{}, assert.AnError
		}
		spam, details := checker.check(context.Background(), "some text", nil)
		t.Logf("spam: %v, details: %+v", spam, details)
		assert.False(t, spam)
		assert.Equal(t, "openai", details.Name)
		assert.Equal(t, "OpenAI error: failed to create chat completion: assert.AnError general error for testing", details.Details)
		assert.Equal(t, "failed to create chat completion: assert.AnError general error for testing", details.Error.Error())
	})

	t.Run("bad encoding", func(t *testing.T) {
		clientMock.CreateChatCompletionFunc = func(
			contextMoqParam context.Context, chatCompletionRequest openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
			return openai.ChatCompletionResponse{
				Choices: []openai.ChatCompletionChoice{{
					Message: openai.ChatCompletionMessage{Content: `bad json`},
				}},
			}, nil
		}
		spam, details := checker.check(context.Background(), "some text", nil)
		t.Logf("spam: %v, details: %+v", spam, details)
		assert.False(t, spam)
		assert.Equal(t, "openai", details.Name)
		assert.Equal(t, "OpenAI error: can't unmarshal response: bad json - invalid character 'b' looking for beginning of value",
			details.Details)
		assert.Equal(t, "can't unmarshal response: bad json - invalid character 'b' looking for beginning of value",
			details.Error.Error())
	})

	t.Run("missing verdict", func(t *testing.T) {
		clientMock.CreateChatCompletionFunc = func(
			contextMoqParam context.Context, chatCompletionRequest openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
			return openai.ChatCompletionResponse{
				Choices: []openai.ChatCompletionChoice{{Message: openai.ChatCompletionMessage{Content: `{}`}}},
			}, nil
		}
		spam, details := checker.check(context.Background(), "some text", nil)
		assert.False(t, spam)
		assert.Equal(t, "OpenAI error: no spam verdict in response: {}", details.Details)
		assert.EqualError(t, details.Error, "no spam verdict in response: {}")
	})

	t.Run("no choices", func(t *testing.T) {
		clientMock.CreateChatCompletionFunc = func(
			contextMoqParam context.Context, chatCompletionRequest openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
			return openai.ChatCompletionResponse{}, nil
		}
		spam, details := checker.check(context.Background(), "some text", nil)
		t.Logf("spam: %v, details: %+v", spam, details)
		assert.False(t, spam)
		assert.Equal(t, "openai", details.Name)
		assert.Equal(t, "OpenAI error: no choices in response", details.Details)
	})
}

func TestOpenAIChecker_NegativeRequestLimits(t *testing.T) {
	clientMock := &mocks.OpenAIClientMock{
		CreateChatCompletionFunc: func(context.Context, openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
			return openai.ChatCompletionResponse{
				Choices: []openai.ChatCompletionChoice{{
					Message: openai.ChatCompletionMessage{Content: `{"spam": true, "reason":"bad text", "confidence":100}`},
				}},
			}, nil
		},
	}

	checker := newOpenAIChecker(clientMock, OpenAIConfig{MaxTokensRequest: -1, MaxSymbolsRequest: -1})
	assert.Equal(t, 1024, checker.params.MaxTokensRequest)
	assert.Equal(t, 8192, checker.params.MaxSymbolsRequest)

	spam, details := checker.check(context.Background(), "some text", nil)
	assert.True(t, spam)
	require.NoError(t, details.Error)
	require.Len(t, clientMock.CreateChatCompletionCalls(), 1)
	assert.Equal(t, "some text", clientMock.CreateChatCompletionCalls()[0].ChatCompletionRequest.Messages[1].Content)
}

func TestOpenAIChecker_CheckWithHistory(t *testing.T) {
	clientMock := &mocks.OpenAIClientMock{
		CreateChatCompletionFunc: func(contextMoqParam context.Context, req openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
			// verify the request contains history
			assert.Contains(t, req.Messages[1].Content, "History:")
			assert.Contains(t, req.Messages[1].Content, `"user1": "first message"`)
			assert.Contains(t, req.Messages[1].Content, `"user2": "second message"`)
			assert.Contains(t, req.Messages[1].Content, `"user1": "third message"`)

			return openai.ChatCompletionResponse{
				Choices: []openai.ChatCompletionChoice{{
					Message: openai.ChatCompletionMessage{Content: `{"spam": true, "reason":"suspicious pattern in history", "confidence":90}`},
				}},
			}, nil
		},
	}

	checker := newOpenAIChecker(clientMock, OpenAIConfig{Model: "gpt-4o-mini"})
	history := []spamcheck.Request{
		{Msg: "first message", UserName: "user1"},
		{Msg: "second message", UserName: "user2"},
		{Msg: "third message", UserName: "user1"},
	}

	spam, details := checker.check(context.Background(), "current message", history)
	t.Logf("spam: %v, details: %+v", spam, details)
	assert.True(t, spam)
	assert.Equal(t, "openai", details.Name)
	assert.Equal(t, "suspicious pattern in history, confidence: 90%", details.Details)
	require.NoError(t, details.Error)
	assert.Len(t, clientMock.CreateChatCompletionCalls(), 1)
}

func TestOpenAIChecker_FormatMessage(t *testing.T) {
	var capturedMsg string
	clientMock := &mocks.OpenAIClientMock{
		CreateChatCompletionFunc: func(contextMoqParam context.Context, req openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
			capturedMsg = req.Messages[1].Content // capture the message being sent
			return openai.ChatCompletionResponse{
				Choices: []openai.ChatCompletionChoice{{
					Message: openai.ChatCompletionMessage{Content: `{"spam": false, "reason":"test message", "confidence":90}`},
				}},
			}, nil
		},
	}

	tests := []struct {
		name            string
		currentMsg      string
		history         []spamcheck.Request
		expectedMessage string
	}{
		{
			name:            "message with no history",
			currentMsg:      "hello world",
			history:         []spamcheck.Request{},
			expectedMessage: "hello world",
		},
		{
			name:       "message with history",
			currentMsg: "current message",
			history: []spamcheck.Request{
				{Msg: "first message", UserName: "user1"},
				{Msg: "second message", UserName: "user2"},
			},
			expectedMessage: `User message:
current message

History:
"user1": "first message"
"user2": "second message"
`,
		},
		{
			name:       "message with empty username in history",
			currentMsg: "current message",
			history: []spamcheck.Request{
				{Msg: "first message", UserName: ""},
				{Msg: "second message", UserName: "user2"},
			},
			expectedMessage: `User message:
current message

History:
"": "first message"
"user2": "second message"
`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clientMock.ResetCalls() // reset mock before each test case
			checker := newOpenAIChecker(clientMock, OpenAIConfig{Model: "gpt-4o-mini"})
			checker.check(context.Background(), tt.currentMsg, tt.history)
			assert.Equal(t, tt.expectedMessage, capturedMsg, "message formatting mismatch")
			assert.Len(t, clientMock.CreateChatCompletionCalls(), 1)
		})
	}
}

func TestStripThoughtTags(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "no thought tags",
			input:    "This is a normal response",
			expected: "This is a normal response",
		},
		{
			name:     "single thought tag",
			input:    "This is <thought>some thinking process</thought> a response with thoughts",
			expected: "This is  a response with thoughts",
		},
		{
			name:     "multiple thought tags",
			input:    "<thought>Initial thinking</thought>Response<thought>More thinking</thought>",
			expected: "Response",
		},
		{
			name:     "multiline thought tags",
			input:    "Start\n<thought>\nMultiline\nthinking\n</thought>\nEnd",
			expected: "Start\n\nEnd",
		},
		{
			name:     "JSON content with thought tags",
			input:    `{"result": "<thought>thinking about spam</thought>This is spam"}`,
			expected: `{"result": "This is spam"}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := stripThoughtTags(tt.input)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestReasoningEffortInRequest(t *testing.T) {
	tests := []struct {
		name            string
		model           string
		reasoningEffort string
		expectInRequest bool
		expectedEffort  string
	}{
		{
			name:            "empty reasoning effort",
			reasoningEffort: "",
			expectInRequest: false,
		},
		{
			name:            "none reasoning effort",
			reasoningEffort: "none",
			expectInRequest: false,
		},
		{
			name:            "low reasoning effort",
			reasoningEffort: "low",
			expectInRequest: true,
			expectedEffort:  "low",
		},
		{
			name:            "medium reasoning effort",
			reasoningEffort: "medium",
			expectInRequest: true,
			expectedEffort:  "medium",
		},
		{
			name:            "high reasoning effort",
			reasoningEffort: "high",
			expectInRequest: true,
			expectedEffort:  "high",
		},
		{
			name:            "off sends none",
			reasoningEffort: "off",
			expectInRequest: true,
			expectedEffort:  "none",
		},
		{
			name:            "off sends none for openai-compatible gemini model",
			model:           "gemini-2.5-flash",
			reasoningEffort: "off",
			expectInRequest: true,
			expectedEffort:  "none",
		},
		{
			name:            "none omitted for gpt-6 model",
			model:           "gpt-6-luna",
			reasoningEffort: "none",
			expectInRequest: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var capturedRequest openai.ChatCompletionRequest

			clientMock := &mocks.OpenAIClientMock{
				CreateChatCompletionFunc: func(ctx context.Context, req openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
					capturedRequest = req
					return openai.ChatCompletionResponse{
						Choices: []openai.ChatCompletionChoice{{
							Message: openai.ChatCompletionMessage{Content: `{"spam": false, "reason":"test", "confidence":90}`},
						}},
					}, nil
				},
			}

			checker := newOpenAIChecker(clientMock, OpenAIConfig{
				Model:           cmp.Or(tt.model, "gpt-4o-mini"),
				ReasoningEffort: tt.reasoningEffort,
			})

			// call the check method to trigger the client call
			checker.check(context.Background(), "test message", nil)

			// verify the reasoning_effort parameter in the request
			if tt.expectInRequest {
				require.Equal(t, tt.expectedEffort, capturedRequest.ReasoningEffort)
			} else {
				require.Empty(t, capturedRequest.ReasoningEffort)
			}
		})
	}
}

func TestBuildSystemPromptWithCustomPrompts(t *testing.T) {
	tests := []struct {
		name          string
		systemPrompt  string
		customPrompts []string
		expected      string
	}{
		{
			name:          "with empty custom prompts",
			systemPrompt:  "Base prompt",
			customPrompts: []string{},
			expected:      "Base prompt",
		},
		{
			name:          "with one custom prompt",
			systemPrompt:  "Base prompt",
			customPrompts: []string{"Check for pattern X"},
			expected:      "Base prompt\n\nAlso, specifically check for these patterns:\n1. Check for pattern X\n",
		},
		{
			name:          "with multiple custom prompts",
			systemPrompt:  "Base prompt",
			customPrompts: []string{"Check for pattern X", "Check for pattern Y", "Watch for price patterns like $X,XXX"},
			expected:      "Base prompt\n\nAlso, specifically check for these patterns:\n1. Check for pattern X\n2. Check for pattern Y\n3. Watch for price patterns like $X,XXX\n",
		},
		{
			name:          "with default prompt when system prompt is empty",
			systemPrompt:  "",
			customPrompts: []string{"Custom pattern check"},
			expected:      defaultPrompt + "\n\nAlso, specifically check for these patterns:\n1. Custom pattern check\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clientMock := &mocks.OpenAIClientMock{
				CreateChatCompletionFunc: func(ctx context.Context, req openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
					return openai.ChatCompletionResponse{
						Choices: []openai.ChatCompletionChoice{{
							Message: openai.ChatCompletionMessage{Content: `{"spam": false, "reason":"test", "confidence":90}`},
						}},
					}, nil
				},
			}

			checker := newOpenAIChecker(clientMock, OpenAIConfig{
				SystemPrompt:  tt.systemPrompt,
				CustomPrompts: tt.customPrompts,
			})

			// test the buildSystemPrompt function
			result := checker.buildSystemPrompt()
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestCustomPromptsInActualRequest(t *testing.T) {
	tests := []struct {
		name          string
		systemPrompt  string
		customPrompts []string
	}{
		{
			name:          "with no custom prompts",
			systemPrompt:  "Base system prompt",
			customPrompts: []string{},
		},
		{
			name:          "with custom prompts",
			systemPrompt:  "Base system prompt",
			customPrompts: []string{"Check for 'will perform X - $Y' pattern", "Watch for excessive emoji usage"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var capturedContent string

			clientMock := &mocks.OpenAIClientMock{
				CreateChatCompletionFunc: func(ctx context.Context, req openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
					capturedContent = req.Messages[0].Content // capture the system message content
					return openai.ChatCompletionResponse{
						Choices: []openai.ChatCompletionChoice{{
							Message: openai.ChatCompletionMessage{Content: `{"spam": false, "reason":"test", "confidence":90}`},
						}},
					}, nil
				},
			}

			checker := newOpenAIChecker(clientMock, OpenAIConfig{
				SystemPrompt:  tt.systemPrompt,
				CustomPrompts: tt.customPrompts,
			})

			// call the check method to trigger the request
			checker.check(context.Background(), "test message", nil)

			// verify the system message in the request contains what we expect
			expectedContent := checker.buildSystemPrompt()
			assert.Equal(t, expectedContent, capturedContent)

			// if we have custom prompts, ensure they are in the system message
			for _, prompt := range tt.customPrompts {
				assert.Contains(t, capturedContent, prompt)
			}
		})
	}
}

func TestIsReasoningModel(t *testing.T) {
	tests := []struct {
		name     string
		model    string
		expected bool
	}{
		{name: "gpt-4o-mini", model: "gpt-4o-mini", expected: false},
		{name: "gpt-4o", model: "gpt-4o", expected: false},
		{name: "gpt-4-turbo", model: "gpt-4-turbo", expected: false},
		{name: "gpt-3.5-turbo", model: "gpt-3.5-turbo", expected: false},
		{name: "o1-mini", model: "o1-mini", expected: true},
		{name: "o1-preview", model: "o1-preview", expected: true},
		{name: "o3-mini", model: "o3-mini", expected: true},
		{name: "o4", model: "o4", expected: true},
		{name: "gpt-5", model: "gpt-5", expected: true},
		{name: "gpt-5-mini", model: "gpt-5-mini", expected: true},
		{name: "gpt-5-turbo", model: "gpt-5-turbo", expected: true},
		{name: "GPT-5", model: "GPT-5", expected: true},
		{name: "gpt-6-luna", model: "gpt-6-luna", expected: true},
		{name: "gpt-6-sol", model: "gpt-6-sol", expected: true},
		{name: "gpt-6.1-sol", model: "gpt-6.1-sol", expected: true},
		{name: "GPT-6", model: "GPT-6", expected: true},
		{name: "O1-MINI", model: "O1-MINI", expected: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			checker := &openAIChecker{params: OpenAIConfig{Model: tt.model}}
			result := checker.isReasoningModel()
			assert.Equal(t, tt.expected, result, "model %s should return %v", tt.model, tt.expected)
		})
	}
}

func TestMaxTokensFieldBasedOnModel(t *testing.T) {
	tests := []struct {
		name                      string
		model                     string
		expectMaxTokens           bool
		expectMaxCompletionTokens bool
	}{
		{name: "standard model uses MaxTokens", model: "gpt-4o-mini", expectMaxTokens: true, expectMaxCompletionTokens: false},
		{name: "gpt-4 uses MaxTokens", model: "gpt-4", expectMaxTokens: true, expectMaxCompletionTokens: false},
		{name: "o1-mini uses MaxCompletionTokens", model: "o1-mini", expectMaxTokens: false, expectMaxCompletionTokens: true},
		{name: "o1-preview uses MaxCompletionTokens", model: "o1-preview", expectMaxTokens: false, expectMaxCompletionTokens: true},
		{name: "gpt-5 uses MaxCompletionTokens", model: "gpt-5", expectMaxTokens: false, expectMaxCompletionTokens: true},
		{name: "gpt-5-mini uses MaxCompletionTokens", model: "gpt-5-mini", expectMaxTokens: false, expectMaxCompletionTokens: true},
		{name: "gpt-6-luna uses MaxCompletionTokens", model: "gpt-6-luna", expectMaxTokens: false, expectMaxCompletionTokens: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var capturedRequest openai.ChatCompletionRequest

			clientMock := &mocks.OpenAIClientMock{
				CreateChatCompletionFunc: func(ctx context.Context, req openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
					capturedRequest = req
					return openai.ChatCompletionResponse{
						Choices: []openai.ChatCompletionChoice{{
							Message: openai.ChatCompletionMessage{Content: `{"spam": false, "reason":"test", "confidence":90}`},
						}},
					}, nil
				},
			}

			checker := newOpenAIChecker(clientMock, OpenAIConfig{
				Model:             tt.model,
				MaxTokensResponse: 100,
			})

			// call the check method to trigger the client call
			checker.check(context.Background(), "test message", nil)

			// verify the correct field is used
			if tt.expectMaxTokens {
				assert.Equal(t, 100, capturedRequest.MaxTokens, "MaxTokens should be set for model %s", tt.model) //nolint:staticcheck // verifies max_tokens is still sent
				assert.Equal(t, 0, capturedRequest.MaxCompletionTokens, "MaxCompletionTokens should not be set for model %s", tt.model)
			}
			if tt.expectMaxCompletionTokens {
				assert.Equal(t, 0, capturedRequest.MaxTokens, "MaxTokens should not be set for model %s", tt.model) //nolint:staticcheck // verifies max_tokens is omitted
				assert.Equal(t, 100, capturedRequest.MaxCompletionTokens, "MaxCompletionTokens should be set for model %s", tt.model)
			}
		})
	}
}

func TestOpenAIChecker_TruncateUTF8(t *testing.T) {
	var capturedMsg string
	clientMock := &mocks.OpenAIClientMock{
		CreateChatCompletionFunc: func(ctx context.Context, req openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
			capturedMsg = req.Messages[1].Content
			return openai.ChatCompletionResponse{
				Choices: []openai.ChatCompletionChoice{{
					Message: openai.ChatCompletionMessage{Content: `{"spam": false, "reason":"ok", "confidence":100}`},
				}},
			}, nil
		},
	}

	// 'Привет' is 12 bytes in UTF-8 (2 bytes per char)
	// '🌞' is 4 bytes
	msg := "Привет🌞"

	t.Run("truncate in middle of 2-byte char", func(t *testing.T) {
		// mock OpenAI client already defined above.
		// we need to use a model that doesn't trigger the real tokenizer
		// or make the tokenizer fail.
		// since we're in a test, let's just make sure it falls back to defaultReducer.
		checker := newOpenAIChecker(clientMock, OpenAIConfig{
			MaxSymbolsRequest: 1, // will take 1 rune in fallback
			MaxTokensRequest:  0, // forces tokenizer to be used if available, but let's test fallback
		})

		checker.check(context.Background(), msg, nil)
		assert.True(t, utf8.ValidString(capturedMsg), "Truncated string should be valid UTF-8. Got: %x", capturedMsg)
	})
}
