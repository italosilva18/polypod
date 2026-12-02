package configval

import (
	"fmt"
	"os"
	"strings"

	"github.com/costa/polypod/internal/config"
)

// ConfigError is a validation error with field path and suggestion.
type ConfigError struct {
	Field      string
	Message    string
	Suggestion string
	Severity   string // "error", "warning"
}

func (e ConfigError) String() string {
	s := fmt.Sprintf("[%s] %s: %s", strings.ToUpper(e.Severity), e.Field, e.Message)
	if e.Suggestion != "" {
		s += fmt.Sprintf(" (sugestao: %s)", e.Suggestion)
	}
	return s
}

// Validate checks a config for errors and warnings.
func Validate(cfg *config.Config) []ConfigError {
	var errs []ConfigError

	// AI config
	nvidiaEnvKey := cfg.AI.Provider == "nvidia" && strings.TrimSpace(os.Getenv("NVIDIA_API_KEY")) != ""
	if cfg.AI.Provider != "chatgpt" && cfg.AI.Provider != "ollama" && !nvidiaEnvKey && (cfg.AI.APIKey == "" || strings.HasPrefix(cfg.AI.APIKey, "sk-your") || cfg.AI.APIKey == "${DEEPSEEK_API_KEY}") {
		suggestion := "defina DEEPSEEK_API_KEY no ambiente ou configure ai.api_key"
		if cfg.AI.Provider == "nvidia" {
			suggestion = "defina NVIDIA_API_KEY no .env privado"
		}
		errs = append(errs, ConfigError{
			Field:      "ai.api_key",
			Message:    "API key nao configurada",
			Suggestion: suggestion,
			Severity:   "error",
		})
	}

	// ChatGPT OAuth resolves its endpoint from the native provider.
	// Requiring a compatibility API URL prevents the operator from starting.
	if cfg.AI.Provider != "chatgpt" && cfg.AI.BaseURL == "" {
		errs = append(errs, ConfigError{
			Field:      "ai.base_url",
			Message:    "base_url vazio",
			Suggestion: "use https://api.deepseek.com/v1 para DeepSeek",
			Severity:   "error",
		})
	}

	if cfg.AI.Model == "" {
		errs = append(errs, ConfigError{
			Field:      "ai.model",
			Message:    "modelo nao especificado",
			Suggestion: "use 'deepseek-chat' para DeepSeek",
			Severity:   "warning",
		})
	}

	if cfg.AI.MaxToks < 100 {
		errs = append(errs, ConfigError{
			Field:      "ai.max_tokens",
			Message:    fmt.Sprintf("max_tokens muito baixo (%d)", cfg.AI.MaxToks),
			Suggestion: "use pelo menos 1024, recomendado 4096",
			Severity:   "warning",
		})
	}

	if cfg.AI.Temp < 0 || cfg.AI.Temp > 2 {
		errs = append(errs, ConfigError{
			Field:      "ai.temperature",
			Message:    fmt.Sprintf("temperature fora do range (%.2f)", cfg.AI.Temp),
			Suggestion: "use valor entre 0.0 e 2.0",
			Severity:   "error",
		})
	}

	// Database (sqlite-only in CLI build)
	if cfg.Database.Enabled {
		validDrivers := map[string]bool{"sqlite": true, "": true}
		if !validDrivers[cfg.Database.Driver] {
			errs = append(errs, ConfigError{
				Field:      "database.driver",
				Message:    fmt.Sprintf("driver desconhecido: %s", cfg.Database.Driver),
				Suggestion: "use 'sqlite' (unico driver suportado no build CLI)",
				Severity:   "error",
			})
		}
	}

	// CLI is the only channel in this build
	if !cfg.CLI.Enabled {
		errs = append(errs, ConfigError{
			Field:      "cli.enabled",
			Message:    "CLI desabilitado em build CLI-only",
			Suggestion: "habilite cli.enabled: true",
			Severity:   "warning",
		})
	}

	// MCP
	for i, m := range cfg.MCP {
		validTransports := map[string]bool{"stdio": true, "sse": true, "http": true}
		if !validTransports[m.Transport] {
			errs = append(errs, ConfigError{
				Field:      fmt.Sprintf("mcp[%d].transport", i),
				Message:    fmt.Sprintf("transport desconhecido: %s", m.Transport),
				Suggestion: "use 'stdio' ou 'sse'",
				Severity:   "error",
			})
		}
		if m.Transport == "stdio" && m.Command == "" {
			errs = append(errs, ConfigError{
				Field:    fmt.Sprintf("mcp[%d].command", i),
				Message:  "command vazio para transport stdio",
				Severity: "error",
			})
		}
		if (m.Transport == "sse" || m.Transport == "http") && m.URL == "" {
			errs = append(errs, ConfigError{
				Field:    fmt.Sprintf("mcp[%d].url", i),
				Message:  "url vazio para transport sse/http",
				Severity: "error",
			})
		}
	}

	// Hooks
	for i, h := range cfg.Hooks {
		validEvents := map[string]bool{
			"SessionStart": true, "SessionEnd": true, "PreToolUse": true,
			"PostToolUse": true, "PreCompact": true, "PostCompact": true,
			"UserPrompt": true, "AssistantResponse": true, "Error": true, "Stop": true,
		}
		if !validEvents[h.Event] {
			errs = append(errs, ConfigError{
				Field:      fmt.Sprintf("hooks[%d].event", i),
				Message:    fmt.Sprintf("evento desconhecido: %s", h.Event),
				Suggestion: "use: SessionStart, PreToolUse, PostToolUse, etc.",
				Severity:   "error",
			})
		}
		validTypes := map[string]bool{"shell": true, "http": true}
		if !validTypes[h.Type] {
			errs = append(errs, ConfigError{
				Field:      fmt.Sprintf("hooks[%d].type", i),
				Message:    fmt.Sprintf("tipo desconhecido: %s", h.Type),
				Suggestion: "use 'shell' ou 'http'",
				Severity:   "error",
			})
		}
	}

	return errs
}

// FormatErrors renders validation errors for terminal display.
func FormatErrors(errs []ConfigError) string {
	if len(errs) == 0 {
		return ""
	}

	var sb strings.Builder
	errorCount := 0
	warnCount := 0

	for _, e := range errs {
		switch e.Severity {
		case "error":
			errorCount++
			fmt.Fprintf(&sb, "\033[31m  [ERRO] %s: %s\033[0m\n", e.Field, e.Message)
		case "warning":
			warnCount++
			fmt.Fprintf(&sb, "\033[33m  [WARN] %s: %s\033[0m\n", e.Field, e.Message)
		}
		if e.Suggestion != "" {
			fmt.Fprintf(&sb, "\033[90m         → %s\033[0m\n", e.Suggestion)
		}
	}

	fmt.Fprintf(&sb, "\n  %d erro(s), %d aviso(s)\n", errorCount, warnCount)
	return sb.String()
}

// HasErrors returns true if there are any error-severity issues.
func HasErrors(errs []ConfigError) bool {
	for _, e := range errs {
		if e.Severity == "error" {
			return true
		}
	}
	return false
}
