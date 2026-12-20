// SPDX-License-Identifier: Apache-2.0
// Copyright (c) 2026 MoleSignal Authors

package provider

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// claudeReply is a Messages API response whose only text block is content.
func claudeReply(content, stopReason string) string {
	reply, _ := json.Marshal(map[string]any{
		"id":            "msg_test",
		"type":          "message",
		"role":          "assistant",
		"model":         "claude-opus-5-5",
		"content":       []map[string]string{{"type": "text", "text": content}},
		"stop_reason":   stopReason,
		"stop_sequence": nil,
		"usage":         map[string]int{"input_tokens": 1, "output_tokens": 1},
	})

	return string(reply)
}

// TestAnthropicRequestShape verifies the batch goes out with a schema of exactly its keys, low
// effort and the server-side fallback, and that the answer is validated like any other.
func TestAnthropicRequestShape(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		keyed := r.Header.Get("x-api-key") == "test-key" || r.Header.Get("Authorization") == "Bearer test-key"
		if r.URL.Path != "/v1/messages" || !keyed {
			t.Errorf("unexpected request %s without the key", r.URL.Path)
		}

		if !strings.Contains(r.Header.Get("anthropic-beta"), "server-side-fallback-2026-07-01") {
			t.Error("expected the server-side fallback beta")
		}

		var request struct {
			Model        string `json:"model"`
			Fallbacks    string `json:"fallbacks"`
			OutputConfig struct {
				Effort string `json:"effort"`
				Format struct {
					Type   string `json:"type"`
					Schema struct {
						Properties           map[string]any `json:"properties"`
						Required             []string       `json:"required"`
						AdditionalProperties bool           `json:"additionalProperties"`
					} `json:"schema"`
				} `json:"format"`
			} `json:"output_config"`
			Messages []struct {
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"messages"`
		}

		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Fatal(err)
		}

		schema := request.OutputConfig.Format.Schema
		if request.Model != "claude-opus-5-5" || request.Fallbacks != "default" || request.OutputConfig.Effort != "low" ||
			request.OutputConfig.Format.Type != "json_schema" || schema.AdditionalProperties ||
			len(schema.Properties) != 2 || strings.Join(schema.Required, ",") != "/a,/b" {
			t.Errorf("unexpected request %+v", request)
		}

		if len(request.Messages) != 1 || !strings.Contains(request.Messages[0].Content[0].Text, `"/a":"Hello {{name}}"`) {
			t.Error("expected the flat batch as the user message")
		}

		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(claudeReply(`{"/a":"Bonjour {{name}}","b":"B"}`, "end_turn")))
	}))
	defer server.Close()

	client := NewAnthropicClient("test-key", server.URL, DefaultAnthropicModel, "", false, 0, 10*time.Second)
	output, err := client.Translate(context.Background(), "en", "fr", map[string]string{"/a": "Hello {{name}}", "/b": "B"})
	if err != nil {
		t.Fatal(err)
	}

	if output["/a"] != "Bonjour {{name}}" || output["/b"] != "B" {
		t.Fatalf("unexpected output %v", output)
	}
}

// TestAnthropicRefusalAndErrors verifies a declined batch and an HTTP error fail without the body.
func TestAnthropicRefusalAndErrors(t *testing.T) {
	status := http.StatusOK
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)

		if status == http.StatusOK {
			w.Write([]byte(claudeReply("", "refusal")))
		} else {
			w.Write([]byte(`{"type":"error","error":{"type":"invalid_request_error","message":"PRIVATE_DETAIL"}}`))
		}
	}))
	defer server.Close()

	client := NewAnthropicClient("test-key", server.URL, DefaultAnthropicModel, "", false, 0, 10*time.Second)
	entries := map[string]string{"/a": "A"}

	if _, err := client.Translate(context.Background(), "en", "fr", entries); err == nil || !strings.Contains(err.Error(), "declined") {
		t.Fatalf("expected a refusal error, got %v", err)
	}

	status = http.StatusBadRequest
	_, err := client.Translate(context.Background(), "en", "fr", entries)
	if err == nil || !strings.Contains(err.Error(), "HTTP 400") || strings.Contains(err.Error(), "PRIVATE_DETAIL") {
		t.Fatalf("expected a bodiless HTTP error, got %v", err)
	}
}
