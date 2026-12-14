param(
    [ValidateSet('all', 'core', 'core-comparisons', 'core-hdr', 'workflow', 'media-metadata', 'media', 'metadata', 'other')]
    [string]$Shard = 'all'
)

$ErrorActionPreference = 'Stop'
$owners = Get-Content -Raw -LiteralPath "$PSScriptRoot/go-test-owners.json" | ConvertFrom-Json -AsHashtable
$packages = @(go list ./...)
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
$packageShard = if ($Shard -in @('core-comparisons', 'core-hdr')) { 'core' } else { $Shard }

$selected = @($packages | Where-Object {
    $owner = switch -Regex ($_) {
        ($owners.core) { 'core'; break }
        ($owners.workflow) { 'workflow'; break }
        ($owners.media) { 'media'; break }
        ($owners.metadata) { 'metadata'; break }
        default { 'other' }
    }
    $Shard -eq 'all' -or $owner -eq $packageShard -or ($Shard -eq 'media-metadata' -and $owner -in @('media', 'metadata'))
})
if ($selected.Count -eq 0) { throw "Go test shard '$Shard' has no packages" }
$selected
