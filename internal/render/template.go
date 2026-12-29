package render

import (
"bytes"
"encoding/json"
"fmt"
"strings"
"text/template"
)

var sensitiveTokens = []string{"code", "otp", "pin", "token", "secret", "password", "key"}

func RenderTemplate(subjectTmpl *string, bodyTmpl string, requiredVars []string, payload map[string]any) (string, string, error) {
if payload == nil {
payload = map[string]any{}
}

for _, name := range requiredVars {
val, ok := payload[name]
if !ok || val == nil {
return "", "", fmt.Errorf("missing required template variable: %s", name)
}
}

body, err := execTextTemplate("body", bodyTmpl, payload)
if err != nil {
return "", "", fmt.Errorf("render body: %w", err)
}

var subject string
if subjectTmpl != nil && strings.TrimSpace(*subjectTmpl) != "" {
subject, err = execTextTemplate("subject", *subjectTmpl, payload)
if err != nil {
return "", "", fmt.Errorf("render subject: %w", err)
}
}

return subject, body, nil
}

func RedactPayload(payload map[string]any) ([]byte, error) {
out := make(map[string]any, len(payload))
for k, v := range payload {
if isSensitiveKey(k) {
out[k] = "***REDACTED***"
} else {
out[k] = v
}
}
return json.Marshal(out)
}

func execTextTemplate(name, raw string, data map[string]any) (string, error) {
tmpl, err := template.New(name).Option("missingkey=error").Parse(raw)
if err != nil {
return "", err
}
var buf bytes.Buffer
if err := tmpl.Execute(&buf, data); err != nil {
return "", err
}
return buf.String(), nil
}

func isSensitiveKey(key string) bool {
lower := strings.ToLower(key)
for _, tok := range sensitiveTokens {
if strings.Contains(lower, tok) {
return true
}
}
return false
}