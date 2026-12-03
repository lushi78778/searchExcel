package resources

import "embed"

// Assets 内嵌前端模板与静态资源，支持单二进制独立运行。
//
//go:embed templates static
var Assets embed.FS
