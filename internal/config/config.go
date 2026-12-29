package config

import (
"bufio"
"os"
"strings"
)

type Config struct {
AppEnv               string
APIPort              string
DatabaseURL          string
RedisAddr            string
SMTPHost             string
SMTPPort             string
WebhookSigningSecret string
}

func Load() Config {
loadDotEnv(".env")

return Config{
AppEnv:               getEnv("APP_ENV", "development"),
APIPort:              getEnv("API_PORT", "8080"),
DatabaseURL:          getEnv("DATABASE_URL", "postgres://barta:barta_dev_pass@localhost:5433/barta_relay?sslmode=disable"),
RedisAddr:            getEnv("REDIS_ADDR", "localhost:6379"),
SMTPHost:             getEnv("SMTP_HOST", "localhost"),
SMTPPort:             getEnv("SMTP_PORT", "1025"),
WebhookSigningSecret: getEnv("WEBHOOK_SIGNING_SECRET", ""),
}
}

func getEnv(key, fallback string) string {
if v := strings.TrimSpace(os.Getenv(key)); v != "" {
return v
}
return fallback
}

func loadDotEnv(path string) {
f, err := os.Open(path)
if err != nil {
return
}
defer f.Close()

scanner := bufio.NewScanner(f)
for scanner.Scan() {
line := strings.TrimSpace(scanner.Text())
if line == "" || strings.HasPrefix(line, "#") {
continue
}
k, v, ok := strings.Cut(line, "=")
if !ok {
continue
}
k = strings.TrimSpace(k)
v = strings.Trim(strings.TrimSpace(v), `"'`)
if k != "" && os.Getenv(k) == "" {
_ = os.Setenv(k, v)
}
}
}