// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.
// SPDX-License-Identifier: MPL-2.0
// 许可范围与来源参见 third_party/xlsimport/NOTICE。
//
// xlsverify 对照 XLS 解析结果与参考 XLSX 的单元格显示值。
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/lushi78778/searchExcel/src/xlsimport"
)

func main() { os.Exit(run()) }
func run() int {
	source := flag.String("xls", "", "待验证的 BIFF8 XLS 路径")
	reference := flag.String("reference", "", "由 LibreOffice 或 Excel 生成的参考 XLSX 路径")
	flag.Parse()
	if *source == "" || *reference == "" {
		flag.Usage()
		return 2
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	book, err := xlsimport.ReadFile(ctx, *source)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	work, err := os.MkdirTemp("", "xlsverify-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	defer os.RemoveAll(work)
	converted := filepath.Join(work, "go.xlsx")
	if err = book.WriteXLSX(ctx, converted); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	result, err := xlsimport.CompareXLSX(ctx, converted, *reference)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	if err = encoder.Encode(result); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if !result.Matched {
		return 1
	}
	return 0
}
