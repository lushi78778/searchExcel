package service

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"searchExcel/internal/sse"
)

// 只读取仓库中的合成样本，全部资料和索引写入测试临时目录。
func xlsFixture(t *testing.T, name string) []byte {
	t.Helper()
	encoded, err := os.ReadFile(filepath.Join("..", "xlsimport", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	packed, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(string(encoded)), ""))
	if err != nil {
		t.Fatal(err)
	}
	r, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	data, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestBuiltinXLSConvertAndSearch(t *testing.T) {
	t.Setenv("CONVERT_WORKERS", "3")
	root := t.TempDir()
	data := xlsFixture(t, "cached.b64")
	paths := []string{"名单.xls", "子目录/名单.XLS", "子目录/再次/名单.xls"}
	for _, name := range paths {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0644); err != nil {
			t.Fatal(err)
		}
	}
	ss := testSearcher(t)
	fs := NewFileService(NewIndexerService(ss), sse.NewBroker())
	if err := fs.convertXlsInDir(root); err != nil {
		t.Fatal(err)
	}
	if err := fs.indexer.processAndIndexDirectory(root, false); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"张三", "000123", "001234", "987654321098765432", "2025-01-02 03:04:05", strings.Repeat("长文本汉字", 2000)} {
		result, hits, err := ss.SearchByID(query)
		if err != nil || hits != uint64(len(paths)) {
			t.Fatalf("检索结果不完整：长度 %d，命中 %d，错误 %v", len(query), hits, err)
		}
		for _, hit := range result[query] {
			if !strings.HasPrefix(hit.FilePath, root+string(os.PathSeparator)) || filepath.Ext(hit.FilePath) != ".xlsx" {
				t.Fatalf("来源路径错误：%s", hit.FilePath)
			}
		}
	}
	for _, name := range paths {
		path := filepath.Join(root, filepath.FromSlash(name))
		after, err := os.ReadFile(path)
		if err != nil || sha256.Sum256(after) != sha256.Sum256(data) {
			t.Fatal("原 XLS 被修改")
		}
		if convertedFile(path) == "" {
			t.Fatal("成功转换未生成标记")
		}
	}
	// 重建复用已完成的转换，不能产生重复输出或重复索引。
	if err := fs.convertXlsInDir(root); err != nil {
		t.Fatal(err)
	}
	if err := fs.indexer.processAndIndexDirectory(root, true); err != nil {
		t.Fatal(err)
	}
	if _, n, err := ss.SearchByID("000123"); err != nil || n != uint64(len(paths)) {
		t.Fatalf("重复整理异常：%d %v", n, err)
	}
}

func TestBuiltinXLSDoesNotOverwrite(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "名单.xls")
	os.WriteFile(source, xlsFixture(t, "cached.b64"), 0644)
	existing := filepath.Join(root, "名单.xlsx")
	os.WriteFile(existing, []byte("已有文件"), 0644)
	fs := NewFileService(nil, sse.NewBroker())
	if err := fs.convertXlsInDir(root); err != nil {
		t.Fatal(err)
	}
	if got := convertedFile(source); got != source+".xlsx" {
		t.Fatalf("文件名冲突处理错误：%s", got)
	}
	if data, _ := os.ReadFile(existing); string(data) != "已有文件" {
		t.Fatal("覆盖已有 XLSX")
	}
}

func TestBuiltinXLSFailureAndCancellation(t *testing.T) {
	// 构造含 FILEPASS (0x002F) 的裸加密 BIFF8 流与损坏文件作为失败样本。
	encrypted := []byte{
		0x09, 0x08, 0x04, 0x00, 0x00, 0x06, 0x05, 0x00, // BOF BIFF8 globals
		0x2f, 0x00, 0x02, 0x00, 0x00, 0x00, // FILEPASS
		0x0a, 0x00, 0x00, 0x00, // EOF
	}
	for name, data := range map[string][]byte{
		"加密": encrypted,
		"损坏": []byte("broken"),
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			source := filepath.Join(root, "失败.xls")
			os.WriteFile(source, data, 0644)
			ss := testSearcher(t)
			ss.db.Exec("INSERT INTO records(identity_code,file_path,sheet_name,header_row_json,data_row_json) VALUES('原索引','old','Sheet1','[]','[]')")
			fs := NewFileService(NewIndexerService(ss), sse.NewBroker())
			fs.processDirectory(root, true)
			if _, n, err := ss.SearchByID("原索引"); err != nil || n != 1 {
				t.Fatal("失败重建丢失旧索引")
			}
			if convertedFile(source) != "" {
				t.Fatal("失败文件被标记为成功")
			}
			matches, _ := filepath.Glob(filepath.Join(root, "*.xlsx"))
			if len(matches) != 0 {
				t.Fatal("失败遗留 XLSX")
			}
			if after, _ := os.ReadFile(source); !bytes.Equal(after, data) {
				t.Fatal("失败后源文件改变")
			}
		})
	}
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "名单.xls"), xlsFixture(t, "cached.b64"), 0644)
	fs := NewFileService(nil, sse.NewBroker())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	fs.ctx = ctx
	if err := fs.convertXlsInDir(root); !errors.Is(err, context.Canceled) {
		t.Fatalf("取消未返回错误：%v", err)
	}
}
