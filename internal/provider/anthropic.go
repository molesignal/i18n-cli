// SPDX-License-Identifier: Apache-2.0
// Copyright (c) 2026 MoleSignal Authors

package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

// DefaultAnthropicModel is the model used when none is configured.
const DefaultAnthropicModel = "claude-opus-5-5"

// anthropicMaxTokens leaves room for a full batch of long strings without streaming.
const anthropicMaxTokens = 16000

// AnthropicClient translates through the Claude Messages API with the official SDK. Each batch
// asks for a JSON object whose schema lists exactly the batch's keys, so the model cannot drop,
// rename or add one.
type AnthropicClient struct {
	Model, Instructions string
	// Plurals tells the model that keys ending in a CLDR plural category are that plural form.
	Plurals bool
	client  anthropic.Client
}

// NewAnthropicClient builds a client. An empty apiKey or baseURL leaves the SDK's own
// resolution in place: ANTHROPIC_API_KEY, a profile from `ant auth login`, ANTHROPIC_BASE_URL.
// The SDK retries HTTP 408, 409, 429 and 5xx itself, up to retries times.
func NewAnthropicClient(apiKey, baseURL, model, instructions string, plurals bool, retries int, timeout time.Duration) *AnthropicClient {
	options := []option.RequestOption{
		option.WithMaxRetries(retries),
		option.WithRequestTimeout(timeout),
		// Never forward API credentials through redirects.
		option.WithHTTPClient(&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}),
	}

	if apiKey != "" {
		options = append(options, option.WithAPIKey(apiKey))
	}

	if baseURL != "" {
		options = append(options, option.WithBaseURL(baseURL))
	}

	return &AnthropicClient{
		Model:        model,
		Instructions: instructions,
		Plurals:      plurals,
		client:       anthropic.NewClient(options...),
	}
}

// Translate validates a batch and allows at most two corrective model-output retries.
func (c *AnthropicClient) Translate(ctx context.Context, source, target string, entries map[string]string) (map[string]string, error) {
	return translateWithCorrections(ctx, c, source, target, entries)
}

// translateAttempt sends one batch; correction is appended to the system prompt after a
// rejected answer.
func (c *AnthropicClient) translateAttempt(ctx context.Context, source, target string, entries map[string]string, correction string) (map[string]string, error) {
	input, _ := json.Marshal(entries)

	message, err := c.client.Beta.Messages.New(ctx, anthropic.BetaMessageNewParams{
		Model:     anthropic.Model(c.Model),
		MaxTokens: anthropicMaxTokens,
		System: []anthropic.BetaTextBlockParam{
			{Text: translationPrompt(source, target, c.Instructions, correction, c.Plurals)},
		},
		Messages: []anthropic.BetaMessageParam{
			anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock(string(input))),
		},
		OutputConfig: anthropic.BetaOutputConfigParam{
			// Translation is a short, well-specified task: low effort keeps cost and time down.
			Effort: anthropic.BetaOutputConfigEffortLow,
			Format: anthropic.BetaJSONOutputFormatParam{Schema: batchSchema(entries)},
		},
		// A batch the model declines is re-run on another model inside the same call.
		Fallbacks: anthropic.BetaFallbacksParamOfDefault(),
		Betas:     []anthropic.AnthropicBeta{anthropic.AnthropicBetaServerSideFallback2026_07_01},
	})
	if err != nil {
		var apiErr *anthropic.Error

		if errors.As(err, &apiErr) {
			// Error bodies can echo credentials or private strings; do not log them.
			return nil, fmt.Errorf("API returned HTTP %d", apiErr.StatusCode)
		}

		return nil, fmt.Errorf("API request failed: %w", err)
	}

	switch message.StopReason {
	case anthropic.BetaStopReasonRefusal:
		return nil, fmt.Errorf("the model declined this batch")
	case anthropic.BetaStopReasonMaxTokens:
		return nil, fmt.Errorf("the answer was cut off at %d tokens; lower --batch-size", anthropicMaxTokens)
	}

	var text strings.Builder

	for _, block := range message.Content {
		if variant, ok := block.AsAny().(anthropic.BetaTextBlock); ok {
			text.WriteString(variant.Text)
		}
	}

	return decodeTranslation(text.String(), entries)
}

// batchSchema is a JSON object schema with one required string property per key and nothing else.
func batchSchema(entries map[string]string) map[string]any {
	keys := make([]string, 0, len(entries))

	for key := range entries {
		keys = append(keys, key)
	}

	sort.Strings(keys)
	properties := make(map[string]any, len(keys))

	for _, key := range keys {
		properties[key] = map[string]string{"type": "string"}
	}

	return map[string]any{
		"type":                 "object",
		"properties":           properties,
		"required":             keys,
		"additionalProperties": false,
	}
}
