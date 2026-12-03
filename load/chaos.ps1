param([int]$Seconds = 60, [int]$KillEverySeconds = 7)
$ErrorActionPreference = 'Stop'
$compose = 'docker compose -f deploy/docker-compose.yml'
$seed = @{name='echo-load';spec=@{steps=@(@{id='work';kind='echo';retry=@{maxAttempts=3;initialBackoff='1s'}})}} | ConvertTo-Json -Depth 8
Invoke-RestMethod http://localhost:8088/v1/workflows -Method Post -ContentType application/json -Body $seed | Out-Null
Start-Process powershell -ArgumentList "-NoProfile -Command k6 run -e API_URL=http://host.docker.internal:8088 -e DURATION=${Seconds}s load/workflows.js" -NoNewWindow
$until=(Get-Date).AddSeconds($Seconds)
while((Get-Date) -lt $until) {
  Start-Sleep -Seconds $KillEverySeconds
  $id = (& $compose ps -q worker).Trim()
  if($id) { docker kill $id | Out-Null; & $compose up -d --no-deps worker | Out-Null }
}
Start-Sleep -Seconds 40 # default 30s lease + 5s recovery sweep
$runs = (Invoke-RestMethod http://localhost:8088/v1/runs?limit=200).items | Where-Object workflowName -eq 'echo-load'
if($runs.Count -eq 0) { throw 'No load-test runs were submitted' }
if(($runs | Where-Object status -ne 'succeeded').Count -gt 0) { throw 'Some chaos-test runs did not succeed' }
foreach($run in $runs) {
  $detail = Invoke-RestMethod "http://localhost:8088/v1/runs/$($run.id)"
  if(($detail.events | Where-Object type -eq 'step.succeeded').Count -ne 1) { throw "Run $($run.id) did not complete exactly once" }
}
Write-Host "PASS: $($runs.Count) runs completed exactly once despite worker kills."
