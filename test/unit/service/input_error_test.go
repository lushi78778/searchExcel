package service_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"

	"github.com/lushi78778/searchExcel/src/config"
	"github.com/lushi78778/searchExcel/src/service"
	"github.com/lushi78778/searchExcel/src/sse"
	"github.com/lushi78778/searchExcel/src/xlsimport"
)

// 只修改项目合成样本的 OLE 流名称，复现缺少 Workbook 数据流，不读取用户文件。
func missingWorkbookFixture(t *testing.T) []byte {
	t.Helper()
	data := xlsFixture(t, "cached.b64")
	name := []byte{'W', 0, 'o', 0, 'r', 0, 'k', 0, 'b', 0, 'o', 0, 'o', 0, 'k', 0}
	other := []byte{'N', 0, 'o', 0, 't', 0, 'A', 0, 'B', 0, 'o', 0, 'o', 0, 'k', 0}
	if !bytes.Contains(data, name) {
		t.Fatal("合成样本没有预期目录项")
	}
	return bytes.Replace(data, name, other, 1)
}

func TestMalformedInputsDoNotStopHealthyFiles(t *testing.T) {
	for _, workers := range []string{"1", "4"} {
		t.Run(workers+"协程", func(t *testing.T) {
			t.Setenv("CONVERT_WORKERS", workers)
			t.Setenv("INDEX_WORKERS", workers)
			root := t.TempDir()
			old := config.Conf.Paths.FilesPath
			config.Conf.Paths.FilesPath = root
			t.Cleanup(func() { config.Conf.Paths.FilesPath = old })
			bad := filepath.Join(root, "00-缺少数据流.xls")
			original := missingWorkbookFixture(t)
			if err := os.WriteFile(bad, original, 0644); err != nil {
				t.Fatal(err)
			}
			if _, err := xlsimport.ReadFile(context.Background(), bad); err == nil || !strings.Contains(err.Error(), "缺少 Workbook 数据流") {
				t.Fatalf("未复现目标报错：%v", err)
			}
			if err := os.WriteFile(filepath.Join(root, "01-正常.xls"), xlsFixture(t, "cached.b64"), 0644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "02-无法解析.xlsx"), []byte("synthetic invalid XLSX"), 0644); err != nil {
				t.Fatal(err)
			}
			syntheticXLSX(t, filepath.Join(root, "03-正常.xlsx"), "HEALTHY")
			ss := testSearcher(t)
			broker := sse.NewBroker()
			updates := make(chan string, 100)
			broker.AddClient(updates)
			defer broker.RemoveClient(updates)
			broker.TryStart("开始")
			service.NewFileService(service.NewIndexerService(ss, broker), broker).ProcessDirectory(root, false)
			job := broker.Snapshot()
			if job.Running || job.Step != "finished" || job.Level != "warning" || !strings.Contains(job.Message, "成功 2 个文件") || !strings.Contains(job.Message, "跳过 2 个文件") {
				t.Fatalf("未继续完成：%+v", job)
			}
			for _, id := range []string{"张三", "HEALTHY"} {
				if _, hits, err := ss.SearchByID(id); err != nil || hits != 1 {
					t.Fatalf("正常文件结果丢失：%s %d %v", id, hits, err)
				}
			}
			explained := false
			for len(updates) > 0 {
				var update sse.ProgressUpdate
				if err := json.Unmarshal([]byte(<-updates), &update); err != nil {
					t.Fatal(err)
				}
				if update.Step == "error" {
					t.Fatal("单文件解析错误中断任务")
				}
				if update.Level == "warning" && strings.Contains(update.Message, "已跳过") && strings.Contains(update.Message, "缺少 Workbook 数据流") {
					explained = true
				}
			}
			if !explained {
				t.Fatal("没有具体的跳过原因")
			}
			if after, err := os.ReadFile(bad); err != nil || !bytes.Equal(after, original) {
				t.Fatal("原文件被修改或移走")
			}
			if service.ConvertedFile(bad) != "" {
				t.Fatal("解析失败文件被标记为成功")
			}
			if !broker.TryStart("下一批") {
				t.Fatal("任务锁未释放")
			}
		})
	}
}

func TestMalformedSheetDiscardsPartialIndex(t *testing.T) {
	t.Setenv("INDEX_WORKERS", "1")
	root := t.TempDir()
	f := excelize.NewFile()
	defer f.Close()
	_ = f.SetCellStr("Sheet1", "A1", "编号")
	for row := 2; row <= 201; row++ {
		_ = f.SetCellStr("Sheet1", fmt.Sprintf("A%d", row), "PARTIAL")
	}
	buffer, err := f.WriteToBuffer()
	if err != nil {
		t.Fatal(err)
	}
	r, err := zip.NewReader(bytes.NewReader(buffer.Bytes()), int64(buffer.Len()))
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	w := zip.NewWriter(&output)
	for _, entry := range r.File {
		input, err := entry.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(input)
		input.Close()
		if err != nil {
			t.Fatal(err)
		}
		if entry.Name == "xl/worksheets/sheet1.xml" {
			data = bytes.Replace(data, []byte(`r="A200"`), []byte(`r="BAD!"`), 1)
		}
		part, err := w.Create(entry.Name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = part.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err = w.Close(); err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(root, "00-中途解析失败.xlsx")
	if err = os.WriteFile(bad, output.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
	// 重新打包截断的 XML，保证 ZIP 校验正确，直接覆盖行迭代静默提前结束的场景。
	var truncated bytes.Buffer
	tw := zip.NewWriter(&truncated)
	for _, entry := range r.File {
		if entry.Name != "xl/worksheets/sheet1.xml" {
			if err := tw.Copy(entry); err != nil {
				t.Fatal(err)
			}
			continue
		}
		data, err := r.Open(entry.Name)
		if err != nil {
			t.Fatal(err)
		}
		sheet, err := io.ReadAll(data)
		if err := errors.Join(err, data.Close()); err != nil {
			t.Fatal(err)
		}
		cut := bytes.Index(sheet, []byte(`r="A200"`))
		if cut < 0 {
			t.Fatal("找不到要截断的单元格")
		}
		part, err := tw.Create(entry.Name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write(sheet[:cut]); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "00-截断.xlsx"), truncated.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	// 确认样本能输出至少一个批次，然后在后续单元格坐标上失败。
	probe, err := excelize.OpenFile(bad)
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Close()
	rows, err := probe.Rows("Sheet1")
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for rows.Next() {
		if _, err = rows.Columns(); err != nil {
			break
		}
		count++
	}
	parseErr := rows.Error()
	rows.Close()
	if count < 129 || (err == nil && parseErr == nil) {
		t.Fatalf("未覆盖批量写入后的解析错误：rows=%d err=%v %v", count, err, parseErr)
	}
	syntheticXLSX(t, filepath.Join(root, "01-正常.xlsx"), "KEPT")
	ss := testSearcher(t)
	broker := sse.NewBroker()
	broker.TryStart("开始")
	if err = service.NewIndexerService(ss, broker).IndexDirectory(root, false); err != nil {
		t.Fatal(err)
	}
	if _, hits, err := ss.SearchByID("PARTIAL"); err != nil || hits != 0 {
		t.Fatalf("失败文件留下部分结果：%d %v", hits, err)
	}
	if _, hits, err := ss.SearchByID("KEPT"); err != nil || hits != 1 {
		t.Fatalf("正常文件未完成：%d %v", hits, err)
	}
	if job := broker.Snapshot(); !strings.Contains(job.Message, "跳过 2 个") {
		t.Fatalf("损坏的输入未报告：%+v", job)
	}
	var orphans int
	if err = ss.GetDB().QueryRow("SELECT COUNT(*) FROM cell_keys k LEFT JOIN excel_rows r ON r.id=k.row_id WHERE r.id IS NULL").Scan(&orphans); err != nil || orphans != 0 {
		t.Fatalf("残留孤立索引：%d %v", orphans, err)
	}
}

func TestDatabaseFailureStillRollsBackRebuild(t *testing.T) {
	root := t.TempDir()
	syntheticXLSX(t, filepath.Join(root, "正常.xlsx"), "NEW")
	ss := testSearcher(t)
	if _, err := ss.GetDB().Exec(`INSERT INTO records(identity_code,file_path,sheet_name,header_row_json,data_row_json) VALUES('OLD','old','S','[]','[]'); CREATE TRIGGER synthetic_failure BEFORE INSERT ON excel_rows BEGIN SELECT RAISE(ABORT,'synthetic database failure'); END;`); err != nil {
		t.Fatal(err)
	}
	if err := service.NewIndexerService(ss, sse.NewBroker()).IndexDirectory(root, true); err == nil {
		t.Fatal("数据库故障被当成单文件问题跳过")
	}
	if _, hits, err := ss.SearchByID("OLD"); err != nil || hits != 1 {
		t.Fatalf("数据库失败后丢失原索引：%d %v", hits, err)
	}
}
