package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	settingOpenRouterKey      = "openrouter_api_key"
	settingOpenRouterModel    = "openrouter_model"
	defaultOpenRouterModel    = "deepseek/deepseek-v4.1-flash-1017"
	openRouterKeyContext      = "openrouter.api_key"
	openRouterTestTimeout     = 30 * time.Second
	openRouterAnalysisTimeout = 3 * time.Minute
	openRouterMaxResponse     = 4 << 20
)

var openRouterEndpoint = "https://openrouter.ai/api/v1/chat/completions"

var errOpenRouterNotConfigured = errors.New("OpenRouter API key or model is not set")

type openRouterMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type openRouterChatRequest struct {
	Model     string              `json:"model"`
	Messages  []openRouterMessage `json:"messages"`
	MaxTokens int                 `json:"max_tokens,omitempty"`
}

type openRouterChatResponse struct {
	Choices []struct {
		Message openRouterMessage `json:"message"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func (ds *dataStore) openRouterKeySaved() (bool, error) {
	_, found, err := ds.setting(settingOpenRouterKey)
	return found, err
}

func (ds *dataStore) saveOpenRouterKey(key string) error {
	sealed, err := ds.secrets.seal(key, openRouterKeyContext)
	if err != nil {
		return err
	}
	return ds.saveSetting(settingOpenRouterKey, sealed)
}

func (ds *dataStore) openRouterKey() (string, bool, error) {
	sealed, found, err := ds.setting(settingOpenRouterKey)
	if err != nil || !found {
		return "", false, err
	}
	key, err := ds.secrets.open(sealed, openRouterKeyContext)
	if err != nil {
		return "", false, fmt.Errorf("failed to decrypt OpenRouter API key: %w", err)
	}
	return key, true, nil
}

func (ds *dataStore) openRouterModel() (string, error) {
	model, found, err := ds.setting(settingOpenRouterModel)
	if err != nil {
		return "", err
	}
	if !found {
		return defaultOpenRouterModel, nil
	}
	return strings.TrimSpace(model), nil
}

func loadOpenRouterConfig() (string, string, error) {
	key, found, err := store.openRouterKey()
	if err != nil {
		return "", "", err
	}
	model, err := store.openRouterModel()
	if err != nil {
		return "", "", err
	}
	if !found || model == "" {
		return "", "", errOpenRouterNotConfigured
	}
	return key, model, nil
}

func openRouterChat(key, model string, messages []openRouterMessage, maxTokens int, timeout time.Duration) (string, error) {
	body, err := json.Marshal(openRouterChatRequest{Model: model, Messages: messages, MaxTokens: maxTokens})
	if err != nil {
		return "", fmt.Errorf("failed to encode request: %w", err)
	}
	request, err := http.NewRequest(http.MethodPost, openRouterEndpoint, bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("failed to build request: %w", err)
	}
	request.Header.Set("Authorization", "Bearer "+key)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-OpenRouter-Title", "Health Analytics")
	client := &http.Client{Timeout: timeout}
	response, err := client.Do(request)
	if err != nil {
		return "", fmt.Errorf("failed to reach OpenRouter: %w", err)
	}
	defer response.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(response.Body, openRouterMaxResponse))
	if err != nil {
		return "", fmt.Errorf("failed to read OpenRouter response: %w", err)
	}
	var result openRouterChatResponse
	if err := json.Unmarshal(raw, &result); err != nil {
		return "", fmt.Errorf("OpenRouter returned HTTP %d with an unreadable response", response.StatusCode)
	}
	if result.Error != nil && result.Error.Message != "" {
		return "", fmt.Errorf("OpenRouter: %s", result.Error.Message)
	}
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("OpenRouter returned HTTP %d", response.StatusCode)
	}
	if len(result.Choices) == 0 {
		return "", errors.New("OpenRouter returned no choices")
	}
	return result.Choices[0].Message.Content, nil
}

func testOpenRouterConnection(key, model string) error {
	_, err := openRouterChat(key, model, []openRouterMessage{{Role: "user", Content: "Reply with OK."}}, 16, openRouterTestTimeout)
	return err
}
