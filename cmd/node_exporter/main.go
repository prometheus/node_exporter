// Copyright 2026 The Prometheus Authors
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
// http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

// Package main 是 node_exporter 的独立部署入口。
//
// node_exporter.go 本身被改为库（package node_exporter_main），
// 由 OneAgent 集成调用。本入口用于将 node_exporter 单独打包部署测试，
// 构建后可直接在 Linux 主机上运行，通过 curl 获取指标。
//
// 构建:
//
//	go build -o node_exporter ./cmd/node_exporter
//
// 运行:
//
//	./node_exporter --web.listen-address=:9100
//	curl http://localhost:9100/OneAgentMetrics
package main

import (
	"fmt"
	"os"

	node_exporter_main "github.com/chaolihf/node_exporter"

	"go.uber.org/zap"
)

func main() {
	logger, err := newLogger()
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to init logger: %v\n", err)
		os.Exit(1)
	}
	defer logger.Sync()

	logger.Info("starting node_exporter (standalone build for deployment test)")
	node_exporter_main.Main(logger)
}

// newLogger 创建一个 zap 生产级日志器，输出到 stdout/stderr，
// 便于容器/systemd 环境直接采集日志。
func newLogger() (*zap.Logger, error) {
	cfg := zap.NewProductionConfig()
	cfg.OutputPaths = []string{"stdout"}
	cfg.ErrorOutputPaths = []string{"stderr"}
	return cfg.Build()
}
