package service_test

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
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
)

func archive(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for name, data := range files {
		f, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func writeArchive(t *testing.T, root string, data []byte) string {
	t.Helper()
	path := filepath.Join(root, "input.zip")
	if err := os.WriteFile(path, data, 0644); err != nil {
		t.Fatal(err)
	}
	return path
}

func testSearcher(t *testing.T) *service.SearcherService {
	t.Helper()
	ss, err := service.OpenSearcher(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	return ss
}

func xlsFixture(t *testing.T, name string) []byte {
	t.Helper()
	encoded, err := os.ReadFile(filepath.Join("..", "..", "testdata", "xls", name))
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

func TestRecursiveZIP(t *testing.T) {
	root := t.TempDir()
	inner := archive(t, map[string][]byte{"深层/名单.XLSX": []byte("fixture"), "说明.txt": []byte("ignored")})
	const longName = "财务部每周维护台账与业务核对原始资料"
	outer := archive(t, map[string][]byte{
		"资料/" + longName + "一.ZIP": inner, "资料/" + longName + "二.zip": inner,
		"资料/旧表.xls": []byte("fixture"), "__MACOSX/._表.xlsx": []byte("ignored"),
	})
	if err := service.ExtractExcel(writeArchive(t, root, outer), root, sse.NewBroker()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "资料", "旧表.xls")); err != nil {
		t.Fatal(err)
	}
	directories, err := filepath.Glob(filepath.Join(root, "资料", "*.z"))
	if err != nil || len(directories) != 2 {
		t.Fatalf("nested ZIP directories must stay distinct: %v, %v", directories, err)
	}
	for _, dir := range directories {
		if len([]rune(filepath.Base(dir))) > 21 {
			t.Fatalf("nested directory name is too long: %s", dir)
		}
		if _, err := os.Stat(filepath.Join(dir, "深层", "名单.XLSX")); err != nil {
			t.Fatal(err)
		}
	}
	for _, suffix := range []string{"一.ZIP", "二.zip"} {
		if _, err := os.Stat(filepath.Join(root, "资料", longName+suffix)); !os.IsNotExist(err) {
			t.Fatalf("nested ZIP must be removed after extraction: %v", err)
		}
	}
}

func TestCorruptArchiveEntryIsNotPublished(t *testing.T) {
	var data bytes.Buffer
	z := zip.NewWriter(&data)
	entry, err := z.CreateHeader(&zip.FileHeader{Name: "corrupt.xlsx", Method: zip.Store})
	if err != nil {
		t.Fatal(err)
	}
	const payload = "uncompressed-content-for-crc-check"
	if _, err := io.WriteString(entry, payload); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	pos := bytes.Index(data.Bytes(), []byte(payload))
	if pos < 0 {
		t.Fatal("missing fixture payload")
	}
	data.Bytes()[pos] ^= 1
	root := t.TempDir()
	archive := writeArchive(t, root, data.Bytes())
	if err := service.ExtractExcel(archive, root, nil); !errors.Is(err, zip.ErrChecksum) {
		t.Fatalf("expected ZIP checksum error, got %v", err)
	}
	files, err := os.ReadDir(root)
	if err != nil || len(files) != 1 || files[0].Name() != filepath.Base(archive) {
		t.Fatalf("partial extraction remained: %v, %v", files, err)
	}
}

func TestInvalidArchives(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files map[string][]byte
		want  string
	}{
		{"traversal", map[string][]byte{"../escape.xlsx": []byte("x")}, "不安全"},
		{"windows traversal", map[string][]byte{"..\\escape.xlsx": []byte("x")}, "不安全"},
		{"empty", map[string][]byte{"说明.txt": []byte("text")}, "没有 Excel"},
		{"corrupt nested", map[string][]byte{"坏包.zip": []byte("bad")}, "无法打开"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			err := service.ExtractExcel(writeArchive(t, root, archive(t, tc.files)), root, sse.NewBroker())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %s", err, tc.want)
			}
		})
	}
}

func TestZIPDepthLimit(t *testing.T) {
	data := archive(t, map[string][]byte{"sheet.xlsx": []byte("x")})
	for i := 0; i < 10; i++ {
		data = archive(t, map[string][]byte{"nested.zip": data})
	}
	root := t.TempDir()
	if err := service.ExtractExcel(writeArchive(t, root, data), root, sse.NewBroker()); err == nil || !strings.Contains(err.Error(), "8 层") {
		t.Fatalf("unexpected %v", err)
	}
}

func TestIndexShortValuesDedupAndReplacement(t *testing.T) {
	ss := testSearcher(t)
	f := excelize.NewFile()
	defer f.Close()
	literal := `编号 "0012"\样本<&>`
	_ = f.SetSheetRow("Sheet1", "A1", &[]string{"姓名", "编号", "重复编号", "特殊值"})
	_ = f.SetSheetRow("Sheet1", "A2", &[]string{"张三", "A+B", "A+B", literal})
	index := func() {
		tx, err := ss.GetDB().Begin()
		if err != nil {
			t.Fatal(err)
		}
		if _, err = ss.IndexExcelFile(tx, "fixture.xlsx", f); err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
		if err = tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	index()
	index()
	results, hits, err := ss.SearchByID(" 张三 \n张三\nA+B\n不存在\n" + literal)
	if err != nil {
		t.Fatal(err)
	}
	if hits != 3 || len(results["张三"]) != 1 || len(results["A+B"]) != 1 || len(results[literal]) != 1 {
		t.Fatalf("unexpected hits: %d, %#v", hits, results)
	}
	if row := results[literal][0].DataRow; len(row) != 4 || row[3] != literal {
		t.Fatalf("unexpected row for escaped key: %#v", row)
	}
	var count int
	_ = ss.GetDB().QueryRow("SELECT COUNT(*) FROM cell_keys").Scan(&count)
	if count != 3 {
		t.Fatalf("duplicate records: %d", count)
	}
	_ = f.SetSheetRow("Sheet1", "A2", &[]string{"李四", "B", "B", ""})
	index()
	r, _, _ := ss.SearchByID("张三\n李四\nB\n" + literal)
	if len(r["张三"]) != 0 || len(r[literal]) != 0 || len(r["B"]) != 1 {
		t.Fatal("reindex did not replace old values")
	}
}

func TestAllUnreadableRebuildPreservesIndex(t *testing.T) {
	ss := testSearcher(t)
	_, _ = ss.GetDB().Exec("INSERT INTO records(identity_code,file_path,sheet_name,header_row_json,data_row_json) VALUES('原数据','old','Sheet1','[]','[]')")
	root := t.TempDir()
	_ = os.WriteFile(filepath.Join(root, "损坏.xlsx"), []byte("bad"), 0644)
	is := service.NewIndexerService(ss, sse.NewBroker())
	if err := is.IndexDirectory(root, true); err != nil {
		t.Fatalf("不可读文件应跳过：%v", err)
	}
	_, n, err := ss.SearchByID("原数据")
	if err != nil || n != 1 {
		t.Fatal("original index lost")
	}
}

func TestConversionWithoutOutputKeepsOriginal(t *testing.T) {
	root := t.TempDir()
	original := filepath.Join(root, "旧表.xls")
	_ = os.WriteFile(original, []byte("original"), 0644)
	fs := service.NewFileService(nil, sse.NewBroker())
	if err := fs.ConvertDirectory(root); err != nil {
		t.Fatalf("解析失败应跳过：%v", err)
	}
	if data, err := os.ReadFile(original); err != nil || string(data) != "original" {
		t.Fatal("original lost")
	}
}

func TestFormattedCellValue(t *testing.T) {
	ss := testSearcher(t)
	f := excelize.NewFile()
	defer f.Close()
	_ = f.SetCellValue("Sheet1", "A1", "编号")
	_ = f.SetCellValue("Sheet1", "A2", 12)
	format := "00000"
	style, err := f.NewStyle(&excelize.Style{CustomNumFmt: &format})
	if err != nil {
		t.Fatal(err)
	}
	_ = f.SetCellStyle("Sheet1", "A2", "A2", style)
	tx, _ := ss.GetDB().Begin()
	if _, err = ss.IndexExcelFile(tx, "formatted.xlsx", f); err != nil {
		t.Fatal(err)
	}
	_ = tx.Commit()
	_, hits, err := ss.SearchByID("00012")
	if err != nil || hits != 1 {
		t.Fatalf("formatted identifier not searchable: %d %v", hits, err)
	}
}

func TestArchiveBudget(t *testing.T) {
	for _, b := range []*service.ArchiveBudget{{Bytes: service.MaxExpandedBytes}, {Entries: service.MaxZipEntries}} {
		root := t.TempDir()
		path := writeArchive(t, root, archive(t, map[string][]byte{"table.xlsx": []byte("x")}))
		if err := service.ExtractArchive(path, root, b, 0); err == nil {
			t.Fatal("archive budget bypassed")
		}
	}
}

func TestUnreadableFileIsPreservedForRetry(t *testing.T) {
	ss := testSearcher(t)
	root := t.TempDir()
	bad := filepath.Join(root, "导入-坏包")
	_ = os.MkdirAll(bad, 0755)
	_ = os.WriteFile(filepath.Join(bad, "broken.xlsx"), []byte("bad"), 0644)
	old := config.Conf.Paths.FilesPath
	config.Conf.Paths.FilesPath = root
	t.Cleanup(func() { config.Conf.Paths.FilesPath = old })
	broker := sse.NewBroker()
	is := service.NewIndexerService(ss, broker)
	fs := service.NewFileService(is, broker)
	fs.ProcessDirectory(bad, false)
	if _, err := os.Stat(filepath.Join(bad, "broken.xlsx")); err != nil {
		t.Fatal(err)
	}
	if job := broker.Snapshot(); job.Step != "finished" || job.Level != "warning" {
		t.Fatalf("解析失败应警告完成：%+v", job)
	}
	if err := is.IndexDirectory(root, true); err != nil {
		t.Fatalf("failed import blocked rebuild: %v", err)
	}
}

func TestMixedLegacyAndNormalizedSearch(t *testing.T) {
	ss := testSearcher(t)
	_, err := ss.GetDB().Exec("INSERT INTO records(identity_code,file_path,sheet_name,header_row_json,data_row_json) VALUES('张三','legacy.xlsx','Sheet1','[\"姓名\"]','[\"张三\"]')")
	if err != nil {
		t.Fatal(err)
	}
	f := excelize.NewFile()
	defer f.Close()
	_ = f.SetSheetRow("Sheet1", "A1", &[]string{"姓名"})
	_ = f.SetSheetRow("Sheet1", "A2", &[]string{"张三"})
	tx, _ := ss.GetDB().Begin()
	if _, err = ss.IndexExcelFile(tx, "new.xlsx", f); err != nil {
		t.Fatal(err)
	}
	_ = tx.Commit()
	_, hits, err := ss.SearchByID("张三")
	if err != nil || hits != 2 {
		t.Fatalf("compatibility: %d %v", hits, err)
	}
	tx, _ = ss.GetDB().Begin()
	if _, err = ss.IndexExcelFile(tx, "legacy.xlsx", f); err != nil {
		t.Fatal(err)
	}
	_ = tx.Commit()
	_, hits, err = ss.SearchByID("张三")
	if err != nil || hits != 2 {
		t.Fatalf("replacement: %d %v", hits, err)
	}
	var old int
	_ = ss.GetDB().QueryRow("SELECT COUNT(*) FROM records").Scan(&old)
	if old != 0 {
		t.Fatal("legacy file not replaced")
	}
}

func TestConcurrentPipelineMatchesSerial(t *testing.T) {
	root := t.TempDir()
	f := benchmarkWorkbook(t, 200, 5)
	for i := 0; i < 8; i++ {
		out, _ := os.Create(filepath.Join(root, fmt.Sprintf("file-%d.xlsx", i)))
		_ = f.Write(out)
		_ = out.Close()
	}
	ss := testSearcher(t)
	t.Setenv("INDEX_WORKERS", "4")
	is := service.NewIndexerService(ss, sse.NewBroker())
	if err := is.IndexDirectory(root, false); err != nil {
		t.Fatal(err)
	}
	var rows, keys int
	_ = ss.GetDB().QueryRow("SELECT COUNT(*) FROM excel_rows").Scan(&rows)
	_ = ss.GetDB().QueryRow("SELECT COUNT(*) FROM cell_keys").Scan(&keys)
	if rows != 1600 || keys != 8000 {
		t.Fatalf("missing data: rows=%d keys=%d", rows, keys)
	}
	t.Setenv("INDEX_WORKERS", "1")
	if err := is.IndexDirectory(root, true); err != nil {
		t.Fatal(err)
	}
	_, hits, err := ss.SearchByID("value-000001-01")
	if err != nil || hits != 8 {
		t.Fatalf("serial mismatch: %d %v", hits, err)
	}
}

func TestCanceledPipelineRollsBack(t *testing.T) {
	ss := testSearcher(t)
	_, _ = ss.GetDB().Exec("INSERT INTO records(identity_code,file_path,sheet_name,header_row_json,data_row_json) VALUES('keep','old','Sheet1','[]','[]')")
	root := t.TempDir()
	f := benchmarkWorkbook(t, 10, 5)
	out, _ := os.Create(filepath.Join(root, "valid.xlsx"))
	_ = f.Write(out)
	_ = out.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	is := service.NewIndexerService(ss, sse.NewBroker())
	is.SetContext(ctx)
	if err := is.IndexDirectory(root, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
	_, hits, err := ss.SearchByID("keep")
	if err != nil || hits != 1 {
		t.Fatal("old index not preserved")
	}
	var n int
	_ = ss.GetDB().QueryRow("SELECT COUNT(*) FROM excel_rows").Scan(&n)
	if n != 0 {
		t.Fatal("partial transaction committed")
	}
}

func TestClearIndexShrinksAndWipesDatabaseFile(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "data.db")
	ss, err := service.OpenSearcher(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()

	f := excelize.NewFile()
	_ = f.SetSheetRow("Sheet1", "A1", &[]string{"姓名", "备注"})
	secret := "待彻底擦除的敏感特征编号_99887766"
	padding := strings.Repeat("填充文本数据用于扩大数据库页占用_", 40)
	for row := 2; row <= 600; row++ {
		axis, _ := excelize.CoordinatesToCellName(1, row)
		_ = f.SetSheetRow("Sheet1", axis, &[]string{secret, padding})
	}
	tx, err := ss.GetDB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ss.IndexExcelFile(tx, "sample.xlsx", f); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	beforeStat, err := os.Stat(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if beforeStat.Size() < 200<<10 {
		t.Fatalf("写入后 data.db 体积异常偏小：%d", beforeStat.Size())
	}

	if err := ss.ClearIndex(); err != nil {
		t.Fatalf("ClearIndex 失败：%v", err)
	}

	afterStat, err := os.Stat(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if afterStat.Size() >= beforeStat.Size()/2 || afterStat.Size() > 128<<10 {
		t.Fatalf("清空后 data.db 未收缩：before=%d after=%d", beforeStat.Size(), afterStat.Size())
	}
	rawBytes, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(rawBytes, []byte(secret)) {
		t.Fatal("清空后 data.db 文件中仍残留旧数据字节")
	}
}

func TestDirectXLSIndexPreservesSearchValues(t *testing.T) {
	t.Setenv("INDEX_WORKERS", "3")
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
	broker := sse.NewBroker()
	is := service.NewIndexerService(ss, broker)
	if err := is.IndexDirectory(root, false); err != nil {
		t.Fatal(err)
	}
	canonicalRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"张三", "000123", "001234", "987654321098765432", "2025-01-02 03:04:05", strings.Repeat("长文本汉字", 2000)} {
		result, hits, err := ss.SearchByID(query)
		if err != nil || hits != uint64(len(paths)) {
			t.Fatalf("检索结果不完整：长度 %d，命中 %d，错误 %v", len(query), hits, err)
		}
		for _, hit := range result[query] {
			if !strings.HasPrefix(hit.FilePath, canonicalRoot+string(os.PathSeparator)) || !strings.EqualFold(filepath.Ext(hit.FilePath), ".xls") {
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
		for _, generated := range []string{strings.TrimSuffix(path, filepath.Ext(path)) + ".xlsx", path + ".xlsx", path + ".converted"} {
			if _, err := os.Stat(generated); !os.IsNotExist(err) {
				t.Fatalf("建立索引后发现中间产物 %s: %v", generated, err)
			}
		}
	}
	if err := is.IndexDirectory(root, true); err != nil {
		t.Fatal(err)
	}
	if _, n, err := ss.SearchByID("000123"); err != nil || n != uint64(len(paths)) {
		t.Fatalf("重复整理异常：%d %v", n, err)
	}
}

func TestBuiltinXLSDoesNotOverwrite(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "名单.xls")
	_ = os.WriteFile(source, xlsFixture(t, "cached.b64"), 0644)
	existing := filepath.Join(root, "名单.xlsx")
	_ = os.WriteFile(existing, []byte("已有文件"), 0644)
	fs := service.NewFileService(nil, sse.NewBroker())
	if err := fs.ConvertDirectory(root); err != nil {
		t.Fatal(err)
	}
	if got := service.ConvertedFile(source); got != source+".xlsx" {
		t.Fatalf("文件名冲突处理错误：%s", got)
	}
	if data, _ := os.ReadFile(existing); string(data) != "已有文件" {
		t.Fatal("覆盖已有 XLSX")
	}
}

func TestRebuildRefreshesChangedXLSAndSkipsStaleConversion(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "名单.xls")
	oldBIFF := xlsFixture(t, "cached.b64")
	newBIFF := bytes.ReplaceAll(oldBIFF, []byte{0x20, 0x5f, 0x09, 0x4e}, []byte{0x75, 0x8d, 0x03, 0x4e}) // 张三 → 赵七
	if bytes.Equal(oldBIFF, newBIFF) {
		t.Fatal("合成 XLS 未包含待替换的文字")
	}
	write := func(path string, data []byte) {
		t.Helper()
		if err := os.WriteFile(path, data, 0644); err != nil {
			t.Fatal(err)
		}
	}
	write(source, oldBIFF)
	syntheticXLSX(t, filepath.Join(root, "正常.xlsx"), "HEALTHY")
	ss := testSearcher(t)
	broker := sse.NewBroker()
	fs := service.NewFileService(service.NewIndexerService(ss, broker), broker)
	expectHits := func(keyword string, expected uint64) {
		t.Helper()
		if _, hits, err := ss.SearchByID(keyword); err != nil || hits != expected {
			t.Fatalf("%s 命中 %d，预期 %d：%v", keyword, hits, expected, err)
		}
	}
	// 模拟升级前导入留下的转换产物和版本标记。
	if err := fs.ConvertDirectory(root); err != nil {
		t.Fatal(err)
	}
	fs.ProcessDirectory(root, false)
	expectHits("张三", 1)
	expectHits("赵七", 0)
	converted := service.ConvertedFile(source)
	if converted == "" {
		t.Fatal("缺少转换产物")
	}
	write(source, newBIFF)
	fs.ProcessDirectory(root, true)
	expectHits("张三", 0)
	expectHits("赵七", 1)
	if service.ConvertedFile(source) != converted {
		t.Fatal("重新整理改变了旧转换产物路径")
	}
	// 旧版标记只含文件名，同样用于识别旧转换产物。
	write(source+".converted", []byte(filepath.Base(converted)))
	write(source, oldBIFF)
	fs.ProcessDirectory(root, true)
	expectHits("张三", 1)
	expectHits("赵七", 0)
	write(source, []byte("corrupt workbook"))
	fs.ProcessDirectory(root, true)
	expectHits("张三", 0)
	expectHits("HEALTHY", 1)
	if job := broker.Snapshot(); job.Step != "finished" || job.Level != "warning" {
		t.Fatalf("损坏的原件未报告跳过：%+v", job)
	}
	if _, err := os.Stat(converted); err != nil {
		t.Fatalf("旧转换文件未保留：%v", err)
	}
}

func TestBuiltinXLSFailureAndCancellation(t *testing.T) {
	encrypted := []byte{
		0x09, 0x08, 0x04, 0x00, 0x00, 0x06, 0x05, 0x00,
		0x2f, 0x00, 0x02, 0x00, 0x00, 0x00,
		0x0a, 0x00, 0x00, 0x00,
	}
	for name, data := range map[string][]byte{
		"加密": encrypted,
		"损坏": []byte("broken"),
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			source := filepath.Join(root, "失败.xls")
			_ = os.WriteFile(source, data, 0644)
			ss := testSearcher(t)
			_, _ = ss.GetDB().Exec("INSERT INTO records(identity_code,file_path,sheet_name,header_row_json,data_row_json) VALUES('原索引','old','Sheet1','[]','[]')")
			broker := sse.NewBroker()
			fs := service.NewFileService(service.NewIndexerService(ss, broker), broker)
			fs.ProcessDirectory(root, true)
			if _, n, err := ss.SearchByID("原索引"); err != nil || n != 1 {
				t.Fatal("失败重建丢失旧索引")
			}
			if service.ConvertedFile(source) != "" {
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
	_ = os.WriteFile(filepath.Join(root, "名单.xls"), xlsFixture(t, "cached.b64"), 0644)
	fs := service.NewFileService(nil, sse.NewBroker())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	fs.SetContext(ctx)
	if err := fs.ConvertDirectory(root); !errors.Is(err, context.Canceled) {
		t.Fatalf("取消未返回错误：%v", err)
	}
}

func TestDuplicateRowsInSameSheetPreservedWithRowNumbers(t *testing.T) {
	ss := testSearcher(t)
	f := excelize.NewFile()
	defer f.Close()
	_ = f.SetSheetRow("Sheet1", "A1", &[]string{"姓名", "部门"})
	_ = f.SetSheetRow("Sheet1", "A2", &[]string{"张三", "销售部"})
	_ = f.SetSheetRow("Sheet1", "A5", &[]string{"张三", "销售部"})
	tx, err := ss.GetDB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = ss.IndexExcelFile(tx, "duplicate-rows.xlsx", f); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	results, hits, err := ss.SearchByID("张三")
	if err != nil || hits != 2 {
		t.Fatalf("同表不同行相同数据被误合并：hits=%d err=%v", hits, err)
	}
	if results["张三"][0].RowNumber != 2 || results["张三"][1].RowNumber != 5 {
		t.Fatalf("返回行号错误：%+v", results["张三"])
	}
}

func TestSQLiteTuningPragmasAndRebuildIndexIntegrity(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "tuned.db")
	ss, err := service.OpenSearcher(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()

	var journalMode string
	var cacheSize int
	if err := ss.GetDB().QueryRow("PRAGMA journal_mode;").Scan(&journalMode); err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(journalMode, "wal") {
		t.Fatalf("预期 WAL 日志模式，实际为 %q", journalMode)
	}
	if err := ss.GetDB().QueryRow("PRAGMA cache_size;").Scan(&cacheSize); err != nil || cacheSize != -32768 {
		t.Fatalf("页缓存配置未生效：size=%d err=%v", cacheSize, err)
	}

	root := t.TempDir()
	syntheticXLSX(t, filepath.Join(root, "样本.xlsx"), "WAL-CHECK-01")
	is := service.NewIndexerService(ss, sse.NewBroker())
	if err := is.IndexDirectory(root, true); err != nil {
		t.Fatal(err)
	}
	var idxCount int
	if err := ss.GetDB().QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name='idx_cell_keys_row'").Scan(&idxCount); err != nil || idxCount != 1 {
		t.Fatalf("重建后二级索引未恢复：count=%d err=%v", idxCount, err)
	}
	if _, hits, err := ss.SearchByID("WAL-CHECK-01"); err != nil || hits != 1 {
		t.Fatalf("WAL 模式下检索异常：hits=%d err=%v", hits, err)
	}
}

func TestContainsAppliesLimitToMatchingRows(t *testing.T) {
	ss := testSearcher(t)
	book := excelize.NewFile()
	defer book.Close()
	headers, first := make([]string, 200), make([]string, 200)
	for i := range first {
		headers[i], first[i] = fmt.Sprintf("列%d", i), fmt.Sprintf("匹配-%03d", i)
	}
	second := []string{"匹配-另一个独立数据行"}
	for i, row := range [][]string{headers, first, second} {
		axis, err := excelize.CoordinatesToCellName(1, i+1)
		if err != nil {
			t.Fatal(err)
		}
		if err := book.SetSheetRow("Sheet1", axis, &row); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := ss.GetDB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := ss.IndexExcelFile(tx, filepath.Join(t.TempDir(), "wide.xlsx"), book); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	for _, ignoreCase := range []bool{false, true} {
		result, hits, err := ss.SearchWithOptions(context.Background(), "匹配", service.SearchOptions{Contains: true, IgnoreCase: ignoreCase})
		rows := result["匹配"]
		if err != nil || hits != 2 || len(rows) != 2 || rows[0].RowNumber != 2 || rows[1].RowNumber != 3 {
			t.Fatalf("命中的两个不同数据行都应当返回，hits=%d err=%v", hits, err)
		}
	}
}

func TestSearchWithOptionsContainsAndIgnoreCase(t *testing.T) {
	ss := testSearcher(t)
	f := excelize.NewFile()
	defer f.Close()
	_ = f.SetSheetRow("Sheet1", "A1", &[]string{"姓名", "编号", "备注"})
	_ = f.SetSheetRow("Sheet1", "A2", &[]string{"张三（离职）", "ORD-2025-AbC", "折扣 100%_测试"})
	_ = f.SetSheetRow("Sheet1", "A3", &[]string{"张三", "ord-2025-xyz", "正常"})
	tx, err := ss.GetDB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = ss.IndexExcelFile(tx, "options.xlsx", f); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	if _, hits, err := ss.SearchWithOptions(ctx, "张三", service.SearchOptions{}); err != nil || hits != 1 {
		t.Fatalf("默认精确匹配异常：hits=%d err=%v", hits, err)
	}
	if _, hits, err := ss.SearchWithOptions(ctx, "张三", service.SearchOptions{Contains: true}); err != nil || hits != 2 {
		t.Fatalf("包含匹配异常：hits=%d err=%v", hits, err)
	}
	if _, hits, err := ss.SearchWithOptions(ctx, "ord-2025-abc", service.SearchOptions{IgnoreCase: true}); err != nil || hits != 1 {
		t.Fatalf("忽略大小写精确匹配异常：hits=%d err=%v", hits, err)
	}
	if _, hits, err := ss.SearchWithOptions(ctx, "ORD-2025", service.SearchOptions{Contains: true, IgnoreCase: true}); err != nil || hits != 2 {
		t.Fatalf("忽略大小写+包含匹配异常：hits=%d err=%v", hits, err)
	}
	// 包含匹配按字面量查找，% 和 _ 不作为通配符。
	if _, hits, err := ss.SearchWithOptions(ctx, "100%_", service.SearchOptions{Contains: true}); err != nil || hits != 1 {
		t.Fatalf("包含匹配特殊字符异常：hits=%d err=%v", hits, err)
	}
}
