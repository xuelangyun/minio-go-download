#!/usr/bin/env bash
set -euo pipefail

echo "==> 0. 生成统一应用图标"
go run ./scripts/genicon

echo "==> 1. 构建 React + TypeScript 前端产物"
(cd web && npm install && npx tsc --noEmit && npm run build)

echo "==> 2. 同步 web/dist 到 internal/webembed/dist"
rm -rf internal/webembed/dist/*
cp -r web/dist/* internal/webembed/dist/

echo "==> 3. 运行 Go 单元测试与静态检查"
go test ./...
go vet ./...

mkdir -p dist

echo "==> 4. 编译 Linux amd64 单二进制 (CGO_ENABLED=0)"
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags="-s -w" -o dist/minio-downloader-linux-amd64 ./cmd/server

echo "==> 5. 编译 Windows amd64 单二进制 (CGO_ENABLED=0)"
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -ldflags="-s -w" -o dist/minio-downloader-windows-amd64.exe ./cmd/server

echo "==> 构建完成！输出目录: dist/"
ls -lh dist/
