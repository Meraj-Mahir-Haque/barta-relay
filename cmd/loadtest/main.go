package main

import (
    "bytes"
    "encoding/json"
    "flag"
    "fmt"
    "io"
    "net/http"
    "os"
    "slices"
    "sync"
    "sync/atomic"
    "time"
)

func main() {
    baseURL := flag.String("url", "http://127.0.0.1:8080", "API base URL")
    apiKey := flag.String("api-key", "barta_dev_key_123", "Tenant X-API-Key")
    total := flag.Int("requests", 200, "Total requests to send")
    concurrency := flag.Int("concurrency", 10, "Concurrent workers")
    channel := flag.String("channel", "WEBHOOK", "Channel: EMAIL, SMS, or WEBHOOK")
    slug := flag.String("template", "baki_payment_reminder", "Active template slug")
    priority := flag.String("priority", "NORMAL", "Priority: OTP_HIGH or NORMAL")
    recipient := flag.String("recipient", "https://example.invalid/webhook", "Recipient address")
    payloadStr := flag.String("payload", `{"Customer":"Rahim Store","DueBDT":"2450"}`, "JSON payload")
    flag.Parse()

    if *total <= 0 || *concurrency <= 0 {
        fmt.Fprintln(os.Stderr, "requests and concurrency must be > 0")
        os.Exit(1)
    }
    if !json.Valid([]byte(*payloadStr)) {
        fmt.Fprintln(os.Stderr, "payload must be valid JSON")
        os.Exit(1)
    }

    bodyBytes, err := json.Marshal(struct {
        Channel      string          `json:"channel"`
        Recipient    string          `json:"recipient"`
        TemplateSlug string          `json:"template_slug"`
        Priority     string          `json:"priority"`
        Payload      json.RawMessage `json:"payload"`
    }{
        Channel:      *channel,
        Recipient:    *recipient,
        TemplateSlug: *slug,
        Priority:     *priority,
        Payload:      json.RawMessage(*payloadStr),
    })
    if err != nil {
        fmt.Fprintf(os.Stderr, "marshal body: %v\n", err)
        os.Exit(1)
    }

    client := &http.Client{
        Timeout: 10 * time.Second,
        Transport: &http.Transport{
            MaxIdleConns:        *concurrency,
            MaxIdleConnsPerHost: *concurrency,
            MaxConnsPerHost:     *concurrency,
        },
    }

    jobs := make(chan int, *total)
    for i := 0; i < *total; i++ {
        jobs <- i
    }
    close(jobs)

    var ok202, ok200, err429, errOther atomic.Int64
    var latMu sync.Mutex
    latencies := make([]time.Duration, 0, *total)
    runID := time.Now().UnixNano()
    endpoint := *baseURL + "/v1/notifications"

    start := time.Now()
    var wg sync.WaitGroup
    for w := 0; w < *concurrency; w++ {
        wg.Add(1)
        go func() {
            defer wg.Done()
            for i := range jobs {
                req, reqErr := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
                if reqErr != nil {
                    errOther.Add(1)
                    continue
                }
                req.Header.Set("Content-Type", "application/json")
                req.Header.Set("X-API-Key", *apiKey)
                req.Header.Set("Idempotency-Key", fmt.Sprintf("lt-%d-%d", runID, i))

                t0 := time.Now()
                resp, doErr := client.Do(req)
                lat := time.Since(t0)
                if doErr != nil {
                    errOther.Add(1)
                    continue
                }
                _, _ = io.Copy(io.Discard, resp.Body)
                _ = resp.Body.Close()

                switch resp.StatusCode {
                case http.StatusAccepted:
                    ok202.Add(1)
                case http.StatusOK:
                    ok200.Add(1)
                case http.StatusTooManyRequests:
                    err429.Add(1)
                default:
                    errOther.Add(1)
                }

                if resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusOK {
                    latMu.Lock()
                    latencies = append(latencies, lat)
                    latMu.Unlock()
                }
            }
        }()
    }
    wg.Wait()
    elapsed := time.Since(start)
    rps := float64(*total) / elapsed.Seconds()

    fmt.Printf("total=%d concurrency=%d elapsed=%s rps=%.1f\n", *total, *concurrency, elapsed.Round(time.Millisecond), rps)
    fmt.Printf("status: 202=%d 200=%d 429=%d other=%d\n", ok202.Load(), ok200.Load(), err429.Load(), errOther.Load())
    if len(latencies) > 0 {
        slices.Sort(latencies)
        fmt.Printf("latency(accepted): p50=%s p95=%s p99=%s max=%s\n",
            percentile(latencies, 0.50).Round(time.Microsecond),
            percentile(latencies, 0.95).Round(time.Microsecond),
            percentile(latencies, 0.99).Round(time.Microsecond),
            latencies[len(latencies)-1].Round(time.Microsecond),
        )
    }
}

func percentile(sorted []time.Duration, p float64) time.Duration {
    if len(sorted) == 0 {
        return 0
    }
    return sorted[int(float64(len(sorted)-1)*p)]
}