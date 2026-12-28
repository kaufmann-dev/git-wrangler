package cli

import (
	"strings"
	"time"

	"github.com/kaufmann-dev/git-wrangler/internal/ai"
	"github.com/kaufmann-dev/git-wrangler/internal/config"
	"github.com/kaufmann-dev/git-wrangler/internal/credentials"
)

type aiSettings struct {
	Config  config.Config
	APIKey  string
	Headers map[string]string
}

func loadAISettings(a *app) (aiSettings, bool) {
	cfg, err := config.Load()
	if err != nil {
		a.plainFailf(codeFailed, "%s", err.Error())
		return aiSettings{}, false
	}
	if cfg.AI.BaseURL == "" {
		a.plainFailf(codeMissingCredentials, "AI base URL is required. Run 'git-wrangler config set ai.base-url <url>'.")
		return aiSettings{}, false
	}
	if cfg.AI.Model == "" {
		a.plainFailf(codeMissingCredentials, "AI model is required. Run 'git-wrangler config set ai.model <model>'.")
		return aiSettings{}, false
	}
	headers, ok := resolveAIHeaders(a, cfg)
	if !ok {
		return aiSettings{}, false
	}
	apiKey := credentials.ResolveAIKey(a.creds, cfg.AI.Provider)
	if apiKey.Err != nil {
		a.plainFailf(codeMissingCredentials, "AI API key could not be read: %s", apiKey.Err.Error())
		return aiSettings{}, false
	}
	if apiKey.Value == "" && !hasAuthHeader(headers) {
		a.plainFailf(codeMissingCredentials, "AI API key is required. Run 'git-wrangler config set ai.api-key' or set GIT_WRANGLER_AI_API_KEY.")
		return aiSettings{}, false
	}
	return aiSettings{Config: cfg, APIKey: apiKey.Value, Headers: headers}, true
}

func resolveAIHeaders(a *app, cfg config.Config) (map[string]string, bool) {
	headers := map[string]string{}
	for name, value := range cfg.AI.Headers {
		canonical, ok := config.CanonicalHeaderName(name)
		if !ok {
			a.plainFailf(codeMissingCredentials, "invalid AI header name %q.", name)
			return nil, false
		}
		headers[canonical] = value
	}
	for _, name := range cfg.AI.SecretHeaders {
		canonical, ok := config.CanonicalHeaderName(name)
		if !ok {
			a.plainFailf(codeMissingCredentials, "invalid AI header name %q.", name)
			return nil, false
		}
		value, err := a.creds.Get(credentials.AIHeaderAccount(cfg.AI.Provider, canonical))
		if err != nil {
			a.plainFailf(codeMissingCredentials, "AI header %s could not be read: %s", canonical, err.Error())
			return nil, false
		}
		headers[canonical] = value
	}
	if len(headers) == 0 {
		return nil, true
	}
	return headers, true
}

func hasAuthHeader(headers map[string]string) bool {
	for name, value := range headers {
		if strings.TrimSpace(value) == "" {
			continue
		}
		switch strings.ToLower(name) {
		case "authorization", "api-key", "x-api-key", "ocp-apim-subscription-key":
			return true
		}
	}
	return false
}

func preflightAI(a *app, settings aiSettings, timeout time.Duration) bool {
	err := ai.Preflight(a.ctx, ai.Config{
		BaseURL: settings.Config.AI.BaseURL,
		Model:   settings.Config.AI.Model,
		APIKey:  settings.APIKey,
		Headers: settings.Headers,
		Timeout: timeout,
	})
	if err == nil {
		return true
	}
	a.plainFailf(codeFailed, "AI API validation failed: %s", err.Error())
	return false
}
