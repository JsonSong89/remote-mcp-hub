param(
    [switch]$All,
    [switch]$LegacyWin,
    [string]$OutDir = "dist"
)

$ErrorActionPreference = "Stop"
$RepoRoot = Split-Path -Parent $MyInvocation.MyCommand.Path
$DistPath = Join-Path $RepoRoot $OutDir
New-Item -ItemType Directory -Force -Path $DistPath | Out-Null

function Build-Binary {
    param(
        [string]$ModuleDir,
        [string]$Pkg,
        [string]$GoOS,
        [string]$GoArch,
        [string]$OutName,
        [string]$GoBin = "go"
    )
    $outFile = Join-Path $DistPath $OutName
    Write-Host "==> Building $OutName ($GoOS/$GoArch) using $GoBin..." -ForegroundColor Cyan
    Push-Location (Join-Path $RepoRoot $ModuleDir)
    try {
        $env:CGO_ENABLED = "0"
        $env:GOWORK = "off"
        $env:GOOS = $GoOS
        $env:GOARCH = $GoArch
        & $GoBin build -trimpath -ldflags="-s -w" -o $outFile $Pkg
        if ($LASTEXITCODE -ne 0) {
            throw "Build failed for $OutName"
        }
    } finally {
        Remove-Item Env:CGO_ENABLED -ErrorAction SilentlyContinue
        Remove-Item Env:GOWORK -ErrorAction SilentlyContinue
        Remove-Item Env:GOOS -ErrorAction SilentlyContinue
        Remove-Item Env:GOARCH -ErrorAction SilentlyContinue
        Pop-Location
    }
}

if ($LegacyWin) {
    $go120 = Get-Command go1.20.14 -ErrorAction SilentlyContinue
    if (-not $go120) {
        Write-Warning "go1.20.14 not found in PATH."
        Write-Host "To build agent binaries compatible with Windows Server 2008 R2 / 2012 / 2012 R2:"
        Write-Host "  go install golang.org/dl/go1.20.14@latest"
        Write-Host "  go1.20.14 download"
        Write-Host "  .\build.ps1 -LegacyWin"
        exit 1
    }
    Build-Binary -ModuleDir "agent" -Pkg "./cmd/rmcp-agent" -GoOS "windows" -GoArch "amd64" -OutName "rmcp-agent-windows-amd64-legacy.exe" -GoBin $go120.Source
    Build-Binary -ModuleDir "agent" -Pkg "./cmd/rmcp-agent" -GoOS "windows" -GoArch "386"   -OutName "rmcp-agent-windows-386-legacy.exe"   -GoBin $go120.Source
    Write-Host "Legacy Windows agent build complete in $DistPath" -ForegroundColor Green
    exit 0
}

if ($All) {
    # Server targets (Go 1.27)
    Build-Binary -ModuleDir "server" -Pkg "./cmd/rmcp-server" -GoOS "linux"   -GoArch "amd64" -OutName "rmcp-server-linux-amd64"
    Build-Binary -ModuleDir "server" -Pkg "./cmd/rmcp-server" -GoOS "linux"   -GoArch "arm64" -OutName "rmcp-server-linux-arm64"
    Build-Binary -ModuleDir "server" -Pkg "./cmd/rmcp-server" -GoOS "windows" -GoArch "amd64" -OutName "rmcp-server-windows-amd64.exe"
    Build-Binary -ModuleDir "server" -Pkg "./cmd/rmcp-server" -GoOS "darwin"  -GoArch "arm64" -OutName "rmcp-server-darwin-arm64"

    # Agent targets (Go 1.20-compatible codebase, built with local Go)
    Build-Binary -ModuleDir "agent"  -Pkg "./cmd/rmcp-agent"  -GoOS "windows" -GoArch "amd64" -OutName "rmcp-agent-windows-amd64.exe"
    Build-Binary -ModuleDir "agent"  -Pkg "./cmd/rmcp-agent"  -GoOS "windows" -GoArch "386"   -OutName "rmcp-agent-windows-386.exe"
    Build-Binary -ModuleDir "agent"  -Pkg "./cmd/rmcp-agent"  -GoOS "linux"   -GoArch "amd64" -OutName "rmcp-agent-linux-amd64"
    Build-Binary -ModuleDir "agent"  -Pkg "./cmd/rmcp-agent"  -GoOS "linux"   -GoArch "arm64" -OutName "rmcp-agent-linux-arm64"
    Build-Binary -ModuleDir "agent"  -Pkg "./cmd/rmcp-agent"  -GoOS "darwin"  -GoArch "arm64" -OutName "rmcp-agent-darwin-arm64"
} else {
    # Current platform (Windows amd64 by default)
    $curOS = (go env GOOS).Trim()
    $curArch = (go env GOARCH).Trim()
    $ext = if ($curOS -eq "windows") { ".exe" } else { "" }
    Build-Binary -ModuleDir "server" -Pkg "./cmd/rmcp-server" -GoOS $curOS -GoArch $curArch -OutName "rmcp-server$ext"
    Build-Binary -ModuleDir "agent"  -Pkg "./cmd/rmcp-agent"  -GoOS $curOS -GoArch $curArch -OutName "rmcp-agent$ext"
}

Copy-Item -Force (Join-Path $RepoRoot "rmcp-agent.example.toml") (Join-Path $DistPath "rmcp-agent.example.toml")
Write-Host "Build succeeded! Artifacts in $DistPath" -ForegroundColor Green
Get-ChildItem $DistPath | Format-Table Name, Length, LastWriteTime
