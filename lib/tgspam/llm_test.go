package tgspam

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/tg-spam/lib/spamcheck"
)

func TestAppendHistoryToLLMMessage(t *testing.T) {
	t.Run("no history", func(t *testing.T) {
		assert.Equal(t, "hello world", appendHistoryToLLMMessage("hello world", nil))
	})

	t.Run("with history", func(t *testing.T) {
		history := []spamcheck.Request{
			{Msg: "first message", UserName: "user1"},
			{Msg: "second message", UserName: ""},
		}

		got := appendHistoryToLLMMessage("current message", history)

		assert.Equal(t, `User message:
current message

History:
"user1": "first message"
"": "second message"
`, got)
	})
}

func TestParseLLMResponse(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    llmResponse
		wantErr string
	}{
		{name: "spam", content: `{"spam": true, "reason": "ad", "confidence": 95}`,
			want: llmResponse{IsSpam: true, Reason: "ad", Confidence: 95}},
		{name: "ham", content: `{"spam": false, "reason": "ok", "confidence": 90}`,
			want: llmResponse{IsSpam: false, Reason: "ok", Confidence: 90}},
		{name: "verdict only", content: `{"spam": true}`, want: llmResponse{IsSpam: true}},
		{name: "empty object", content: `{}`, wantErr: "no spam verdict in response: {}"},
		{name: "null verdict", content: `{"spam": null, "reason": "ok"}`,
			wantErr: `no spam verdict in response: {"spam": null, "reason": "ok"}`},
		{name: "verdict missing", content: `{"reason": "ok", "confidence": 90}`,
			wantErr: `no spam verdict in response: {"reason": "ok", "confidence": 90}`},
		{name: "null document", content: `null`, wantErr: "no spam verdict in response: null"},
		{name: "not json", content: `bad`,
			wantErr: "can't unmarshal response: bad - invalid character 'b' looking for beginning of value"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseLLMResponse(tt.content)
			if tt.wantErr != "" {
				require.EqualError(t, err, tt.wantErr)
				assert.Equal(t, llmResponse{}, got)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestRunLLMProviderCheck(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		calls := 0
		spam, details := runLLMProviderCheck(context.Background(), "openai", "OpenAI", 3, "test message", nil,
			func(_ context.Context, msg string) (llmResponse, error) {
				calls++
				assert.Equal(t, "test message", msg)
				return llmResponse{IsSpam: true, Reason: "bad text.", Confidence: 91}, nil
			},
		)

		assert.True(t, spam)
		assert.Equal(t, 1, calls)
		assert.Equal(t, "openai", details.Name)
		assert.Equal(t, "bad text, confidence: 91%", details.Details)
		assert.NoError(t, details.Error)
	})

	t.Run("retries until success", func(t *testing.T) {
		calls := 0
		history := []spamcheck.Request{{Msg: "prev", UserName: "alice"}}

		spam, details := runLLMProviderCheck(context.Background(), "gemini", "Gemini", 3, "current", history,
			func(_ context.Context, msg string) (llmResponse, error) {
				calls++
				assert.Equal(t, "User message:\ncurrent\n\nHistory:\n\"alice\": \"prev\"\n", msg)
				if calls < 3 {
					return llmResponse{}, errors.New("temporary failure")
				}
				return llmResponse{IsSpam: false, Reason: "looks fine", Confidence: 42}, nil
			},
		)

		assert.False(t, spam)
		assert.Equal(t, 3, calls)
		assert.Equal(t, "gemini", details.Name)
		assert.Equal(t, "looks fine, confidence: 42%", details.Details)
		assert.NoError(t, details.Error)
	})

	t.Run("retry count defaults to one", func(t *testing.T) {
		calls := 0

		spam, details := runLLMProviderCheck(context.Background(), "gemini", "Gemini", 0, "test", nil,
			func(_ context.Context, msg string) (llmResponse, error) {
				calls++
				return llmResponse{}, errors.New("boom")
			},
		)

		require.False(t, spam)
		assert.Equal(t, 1, calls)
		assert.Equal(t, "gemini", details.Name)
		assert.Equal(t, "Gemini error: boom", details.Details)
		require.Error(t, details.Error)
		assert.EqualError(t, details.Error, "boom")
	})
}
