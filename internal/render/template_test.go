package render

import (
"encoding/json"
"strings"
"testing"
)

func TestRenderTemplate(t *testing.T) {
subj := "Login code for {{.Name}}"
gotSubj, gotBody, err := RenderTemplate(&subj, "OTP: {{.Code}}", []string{"Name", "Code"}, map[string]any{
"Name": "Meraj",
"Code": "482910",
})
if err != nil {
t.Fatalf("unexpected error: %v", err)
}
if gotSubj != "Login code for Meraj" {
t.Fatalf("subject mismatch: got %q", gotSubj)
}
if gotBody != "OTP: 482910" {
t.Fatalf("body mismatch: got %q", gotBody)
}

// Nil subject is allowed (e.g. SMS).
gotSubj, gotBody, err = RenderTemplate(nil, "Hi {{.Name}}", []string{"Name"}, map[string]any{"Name": "Meraj"})
if err != nil {
t.Fatalf("unexpected error with nil subject: %v", err)
}
if gotSubj != "" || gotBody != "Hi Meraj" {
t.Fatalf("unexpected nil-subject output: %q / %q", gotSubj, gotBody)
}
}

func TestRenderTemplateMissingVars(t *testing.T) {
_, _, err := RenderTemplate(nil, "OTP: {{.Code}}", []string{"Code"}, map[string]any{"Name": "Meraj"})
if err == nil || !strings.Contains(err.Error(), "Code") {
t.Fatalf("expected missing required var error for Code, got %v", err)
}

// Missing key referenced in template fails even when not listed in requiredVars.
_, _, err = RenderTemplate(nil, "Hi {{.Unknown}}", nil, map[string]any{"Name": "Meraj"})
if err == nil {
t.Fatal("expected error for missing template key")
}
}

func TestRedactPayload(t *testing.T) {
raw, err := RedactPayload(map[string]any{
"Name":         "Meraj",
"Amount":       500,
"Code":         "482910",
"otp_value":    "112233",
"user_pin":     "9999",
"access_token": "tok_abc",
"clientSecret": "shh",
"password":     "hunter2",
"apiKey":       "key_123",
})
if err != nil {
t.Fatalf("unexpected error: %v", err)
}

var got map[string]any
if err := json.Unmarshal(raw, &got); err != nil {
t.Fatalf("invalid json output: %v", err)
}

if got["Name"] != "Meraj" || got["Amount"] != float64(500) {
t.Fatalf("non-sensitive fields altered: %v", got)
}
for _, k := range []string{"Code", "otp_value", "user_pin", "access_token", "clientSecret", "password", "apiKey"} {
if got[k] != "***REDACTED***" {
t.Fatalf("expected %s to be redacted, got %v", k, got[k])
}
}
}