package provider

import (
    "context"
    "io"
    "log/slog"
    "net/http"
    "net/http/httptest"
    "sync/atomic"
    "testing"
    "time"
)

func TestWebhookSignatureHelpers(t *testing.T) {
    body := []byte(`{"channel":"WEBHOOK","body":"hello"}`)
    sig := SignWebhookPayload("top-secret", "1700000000", body)

    if !VerifyWebhookSignature("top-secret", "1700000000", sig, body) {
        t.Fatal("expected valid signature to verify")
    }
    if VerifyWebhookSignature("wrong-secret", "1700000000", sig, body) {
        t.Fatal("expected wrong secret to fail verification")
    }
    if VerifyWebhookSignature("top-secret", "1700000000", sig, []byte(`{"channel":"WEBHOOK","body":"tampered"}`)) {
        t.Fatal("expected tampered body to fail verification")
    }
}

func TestWebhookSenderSignsAndClassifiesStatuses(t *testing.T) {
    const secret = "webhook-test-secret"
    var gotStatus atomic.Int32
    gotStatus.Store(http.StatusOK)

    var sigValid atomic.Bool
    srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        body, _ := io.ReadAll(r.Body)
        ts := r.Header.Get("X-Barta-Timestamp")
        sig := r.Header.Get("X-Barta-Signature-256")
        sigValid.Store(VerifyWebhookSignature(secret, ts, sig, body))
        w.WriteHeader(int(gotStatus.Load()))
    }))
    defer srv.Close()

    logger := slog.New(slog.NewTextHandler(io.Discard, nil))
    sender := NewWebhookSender("primary-webhook", secret, "", 2*time.Second, logger)

    rec := sender.Send(context.Background(), Message{Channel: "WEBHOOK", Recipient: srv.URL, Body: "low stock"})
    if rec.Outcome != OutcomeSuccess || !sigValid.Load() {
        t.Fatalf("expected SUCCESS with valid signature, got outcome=%s sigValid=%v err=%s", rec.Outcome, sigValid.Load(), rec.ErrorSummary)
    }

    gotStatus.Store(http.StatusBadRequest)
    rec400 := sender.Send(context.Background(), Message{Channel: "WEBHOOK", Recipient: srv.URL, Body: "bad"})
    if rec400.Outcome != OutcomeHTTP4XX || rec400.Retryable {
        t.Fatalf("expected non-retryable HTTP_4XX, got outcome=%s retryable=%v", rec400.Outcome, rec400.Retryable)
    }
}

func TestHTTPSMSFailoverAndTimeout(t *testing.T) {
    var mode atomic.Int32 // 0=200, 1=500, 2=timeout, 3=400
    primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        switch mode.Load() {
        case 1:
            w.WriteHeader(http.StatusInternalServerError)
        case 2:
            select {
            case <-time.After(300 * time.Millisecond):
                w.WriteHeader(http.StatusOK)
            case <-r.Context().Done():
            }
        case 3:
            w.WriteHeader(http.StatusBadRequest)
        default:
            w.WriteHeader(http.StatusOK)
        }
    }))
    defer primarySrv.Close()

    fallbackSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        w.WriteHeader(http.StatusOK)
    }))
    defer fallbackSrv.Close()

    logger := slog.New(slog.NewTextHandler(io.Discard, nil))
    primary := NewHTTPSMSSender("primary-sms", primarySrv.URL, 100*time.Millisecond, logger)
    fallback := NewHTTPSMSSender("fallback-sms", fallbackSrv.URL, 500*time.Millisecond, logger)
    fs := newFailoverSenderWithTimeout(primary, fallback, logger, 5*time.Second)

    mode.Store(3)
    for range 4 {
        att := fs.SendWithFailover(context.Background(), Message{Channel: "SMS", Recipient: "+8801700000000", Body: "x"})
        if len(att) != 1 || att[0].Outcome != OutcomeHTTP4XX {
            t.Fatalf("expected single HTTP_4XX attempt on 400, got %+v", att)
        }
    }
    if fs.State() != "closed" {
        t.Fatalf("expected breaker to stay closed after 400s, got %s", fs.State())
    }

    mode.Store(2)
    attTO := fs.SendWithFailover(context.Background(), Message{Channel: "SMS", Recipient: "+8801700000000", Body: "x"})
    if len(attTO) != 2 || attTO[0].Outcome != OutcomeTimeout || attTO[1].Outcome != OutcomeSuccess {
        t.Fatalf("expected TIMEOUT -> fallback SUCCESS, got %+v", attTO)
    }

    mode.Store(1)
    _ = fs.SendWithFailover(context.Background(), Message{Channel: "SMS", Recipient: "+8801700000000", Body: "x"})
    _ = fs.SendWithFailover(context.Background(), Message{Channel: "SMS", Recipient: "+8801700000000", Body: "x"})
    if fs.State() != "open" {
        t.Fatalf("expected breaker open after 3 failures, got %s", fs.State())
    }

    attSkip := fs.SendWithFailover(context.Background(), Message{Channel: "SMS", Recipient: "+8801700000000", Body: "x"})
    if len(attSkip) != 2 || attSkip[0].Outcome != OutcomeCircuitOpenSkip || attSkip[1].ProviderName != "fallback-sms" {
        t.Fatalf("expected CIRCUIT_OPEN_SKIP -> fallback-sms, got %+v", attSkip)
    }
}