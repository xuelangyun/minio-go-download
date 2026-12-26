$ErrorActionPreference = "Stop"

Write-Host "==> 0. 生成统一应用图标"
go run ./scripts/genicon

Write-Host "==> 1. 构建 React + TypeScript 前端产物"
Push-Location web
npm install
npx tsc --noEmit
npm run build
Pop-Location

Write-Host "==> 2. 同步 web/dist 到 internal/webembed/dist"
if (Test-Path "internal/webembed/dist") {
    Remove-Item -Recurse -Force "internal/webembed/dist/*"
}
Copy-Item -Recurse -Force "web/dist/*" "internal/webembed/dist/"

Write-Host "==> 3. 运行 Go 单元测试与静态检查"
go test ./...
go vet ./...

New-Item -ItemType Directory -Force -Path "dist" | Out-Null

Write-Host "==> 4. 编译 Windows amd64 单二进制 (CGO_ENABLED=0)"
$env:CGO_ENABLED = "0"
$env:GOOS = "windows"
$env:GOARCH = "amd64"
go build -ldflags="-s -w" -o "dist/minio-downloader-windows-amd64.exe" ./cmd/server

Write-Host "==> 5. 编译 Linux amd64 单二进制 (CGO_ENABLED=0)"
$env:CGO_ENABLED = "0"
$env:GOOS = "linux"
$env:GOARCH = "amd64"
go build -ldflags="-s -w" -o "dist/minio-downloader-linux-amd64" ./cmd/server

Write-Host "==> 构建完成！输出目录: dist/"
Get-ChildItem dist
