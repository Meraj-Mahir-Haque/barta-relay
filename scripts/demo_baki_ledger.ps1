param(
  [string]$BaseUrl = "http://127.0.0.1:8080",
  [string]$ApiKey = "barta_dev_key_123"
)

$ErrorActionPreference = "Stop"
$hdr = @{ "X-API-Key" = $ApiKey }

function Ensure-ActiveTemplate {
  param(
    [string]$Channel,
    [string]$Slug,
    [string]$Subject,
    [string]$Body,
    [string[]]$RequiredVars
  )
  try {
    Invoke-RestMethod -Method Post -Uri "$BaseUrl/v1/templates" -Headers $hdr -ContentType "application/json" -Body (@{ slug = $Slug; channel = $Channel } | ConvertTo-Json) | Out-Null
  } catch {
    if (-not $_.Exception.Response -or [int]$_.Exception.Response.StatusCode -ne 409) { throw }
  }
  $versions = (Invoke-RestMethod -Method Get -Uri "$BaseUrl/v1/templates/$Channel/$Slug/versions" -Headers $hdr).versions
  if (-not ($versions | Where-Object { $_.status -eq "ACTIVE" })) {
    $payload = @{ body = $Body; required_vars = $RequiredVars }
    if ($Subject) { $payload.subject = $Subject }
    $ver = Invoke-RestMethod -Method Post -Uri "$BaseUrl/v1/templates/$Channel/$Slug/versions" -Headers $hdr -ContentType "application/json" -Body ($payload | ConvertTo-Json)
    Invoke-RestMethod -Method Post -Uri "$BaseUrl/v1/templates/$Channel/$Slug/versions/$($ver.version)/activate" -Headers $hdr | Out-Null
  }
}

function Send-AndWait {
  param([string]$Label, [hashtable]$ReqBody)
  $eh = @{ "X-API-Key" = $ApiKey; "Idempotency-Key" = "demo-$Label-$([DateTimeOffset]::UtcNow.ToUnixTimeMilliseconds())" }
  $n = Invoke-RestMethod -Method Post -Uri "$BaseUrl/v1/notifications" -Headers $eh -ContentType "application/json" -Body ($ReqBody | ConvertTo-Json -Depth 4)
  $g = $n
  for ($i = 0; $i -lt 12; $i++) {
    Start-Sleep -Milliseconds 500
    $g = Invoke-RestMethod -Method Get -Uri "$BaseUrl/v1/notifications/$($n.id)" -Headers $hdr
    if ($g.status -in @("SENT", "DEAD_LETTER")) { break }
  }
  $att = @(Invoke-RestMethod -Method Get -Uri "$BaseUrl/v1/notifications/$($n.id)/attempts" -Headers $hdr)
  $trace = ($att | ForEach-Object { "#$($_.attempt_no):$($_.provider_name):$($_.outcome)" }) -join " -> "
  "$Label => status=$($g.status) provider=$($g.provider_used) attempts=$trace"
}

Ensure-ActiveTemplate -Channel "EMAIL" -Slug "baki_low_stock" -Subject "Low stock: {{.Product}}" -Body "Alert for {{.Shop}}: {{.Product}} is down to {{.Qty}} units." -RequiredVars @("Shop","Product","Qty")
Ensure-ActiveTemplate -Channel "WEBHOOK" -Slug "baki_payment_reminder" -Subject "" -Body '{"customer":"{{.Customer}}","due_bdt":"{{.DueBDT}}"}' -RequiredVars @("Customer","DueBDT")

Send-AndWait -Label "low-stock" -ReqBody @{
  channel = "EMAIL"
  recipient = "owner@dhakageneral.local"
  template_slug = "baki_low_stock"
  priority = "NORMAL"
  payload = @{ Shop = "Dhaka General Store"; Product = "Soybean Oil (2L Bottle)"; Qty = 3 }
}

Send-AndWait -Label "baki-reminder" -ReqBody @{
  channel = "WEBHOOK"
  recipient = "http://mock-sms:8090/webhook/primary"
  template_slug = "baki_payment_reminder"
  priority = "NORMAL"
  payload = @{ Customer = "Rahim Store"; DueBDT = "2450" }
}