// 独立验证工具仅使用合成资料，在临时目录启动待测程序，不访问用户资料库。
package main

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// 构建时注入仓库中已存在的合成 BIFF 样本，不携带用户工作簿。
var fixtureBase64 string

var buildVersion, releaseStatus = "dev", "preview"

var client = &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil}}

type receipt struct {
	ProgramSHA256 string   `json:"program_sha256,omitempty"`
	Toolchain     string   `json:"toolchain"`
	System        string   `json:"system"`
	Arch          string   `json:"arch"`
	Started       string   `json:"started"`
	Checks        []string `json:"checks"`
	Passed        bool     `json:"passed"`
	Error         string   `json:"error,omitempty"`
	Seconds       float64  `json:"seconds"`
	Log           string   `json:"log,omitempty"`
}

type server struct {
	command *exec.Cmd
	done    chan error
	address string
	logPath string
}

func start(program, directory string) (*server, error) {
	logPath := filepath.Join(directory, "server.log")
	log, err := os.Create(logPath)
	if err != nil {
		return nil, err
	}
	command := exec.Command(program, "-config", filepath.Join(directory, "config.yaml"))
	command.Dir = directory
	// 防止验证进程弹出页面或继承用户的目录、并发配置。
	for _, item := range os.Environ() {
		key := strings.ToUpper(strings.SplitN(item, "=", 2)[0])
		if key != "CI" && key != "CONFIG_PATH" && key != "CONVERT_WORKERS" && key != "INDEX_WORKERS" && key != "EXTRACT_WORKERS" && key != "UNZIP_WORKERS" {
			command.Env = append(command.Env, item)
		}
	}
	command.Env = append(command.Env, "CI=1")
	command.Stdout, command.Stderr = log, log
	if err = command.Start(); err != nil {
		log.Close()
		return nil, err
	}
	s := &server{command: command, done: make(chan error, 1), logPath: logPath}
	go func() { err := command.Wait(); log.Close(); s.done <- err }()
	pattern := regexp.MustCompile(`http://127\.0\.0\.1:[0-9]+`)
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		data, _ := os.ReadFile(logPath)
		if address := pattern.FindString(string(data)); address != "" {
			if _, err := request("GET", address+"/api/system/status", "", nil); err == nil {
				s.address = address
				return s, nil
			}
		}
		select {
		case err := <-s.done:
			return nil, fmt.Errorf("待测程序提前退出：%v\n%s", err, data)
		default:
		}
		time.Sleep(100 * time.Millisecond)
	}
	s.stop()
	return nil, fmt.Errorf("等待待测程序启动超时，日志：%s", logPath)
}

func (s *server) stop() {
	if s == nil {
		return
	}
	// 有意模拟进程异常结束，验证数据库恢复；只结束本工具创建的进程。
	_ = s.command.Process.Kill()
	<-s.done
}

func request(method, address, contentType string, body io.Reader) ([]byte, error) {
	req, err := http.NewRequest(method, address, body)
	if err != nil {
		return nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if method == http.MethodPost {
		req.Header.Set("X-Requested-With", "searchExcel")
	}
	response, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d：%s", response.StatusCode, data)
	}
	return data, nil
}

func archive(files map[string][]byte) ([]byte, error) {
	var buffer bytes.Buffer
	w := zip.NewWriter(&buffer)
	for name, data := range files {
		entry, err := w.Create(name)
		if err != nil {
			return nil, err
		}
		if _, err = entry.Write(data); err != nil {
			return nil, err
		}
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

func sampleXLS() ([]byte, error) {
	compressed, err := base64.StdEncoding.DecodeString(fixtureBase64)
	if err != nil {
		return nil, err
	}
	reader, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return nil, fmt.Errorf("缺少构建时注入的合成 XLS 样本：%w", err)
	}
	defer reader.Close()
	return io.ReadAll(reader)
}

func samples(xls []byte) ([]byte, error) {
	xlsx, err := archive(map[string][]byte{
		"[Content_Types].xml":        []byte(`<?xml version="1.0" encoding="UTF-8"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/><Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/></Types>`),
		"_rels/.rels":                []byte(`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/></Relationships>`),
		"xl/workbook.xml":            []byte(`<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="合成资料" sheetId="1" r:id="rId1"/></sheets></workbook>`),
		"xl/_rels/workbook.xml.rels": []byte(`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/></Relationships>`),
		"xl/worksheets/sheet1.xml":   []byte(`<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData><row r="1"><c r="A1" t="inlineStr"><is><t>编号</t></is></c></row><row r="2"><c r="A2" t="inlineStr"><is><t>WIN7-VERIFY-001</t></is></c></row></sheetData></worksheet>`),
	})
	if err != nil {
		return nil, err
	}
	nested, err := archive(map[string][]byte{"旧版/样本.xls": xls})
	if err != nil {
		return nil, err
	}
	return archive(map[string][]byte{"资料/样本.xlsx": xlsx, "内嵌.zip": nested, "损坏.xls": []byte("synthetic invalid workbook")})
}

func verify(program string, report *receipt) (err error) {
	directory, err := os.MkdirTemp("", "搜表 兼容检查 (合成资料)!")
	if err != nil {
		return err
	}
	defer os.RemoveAll(directory)
	defer func() {
		if err != nil {
			data, _ := os.ReadFile(filepath.Join(directory, "server.log"))
			report.Log = string(data)
		}
	}()
	config := "server:\n  port: \"8080\"\npaths:\n  files_path: ./files\ndatabase:\n  path: ./data.db\n"
	if err = os.WriteFile(filepath.Join(directory, "config.yaml"), []byte(config), 0600); err != nil {
		return err
	}
	// 8080 可用时由检查工具占住，强制待测程序选择空闲端口；已有服务占用时同样应能启动。
	occupied, _ := net.Listen("tcp4", "127.0.0.1:8080")
	if occupied != nil {
		defer occupied.Close()
	}
	s, err := start(program, directory)
	if err != nil {
		return err
	}
	defer func() { s.stop() }()
	check := func(name string) { report.Checks = append(report.Checks, name); fmt.Println("通过：" + name) }
	if strings.HasSuffix(s.address, ":8080") {
		return fmt.Errorf("没有避开已占用端口")
	}
	check("中文临时目录启动、数据库初始化与空闲端口选择")
	for _, path := range []string{"/", "/static/js/compat.js", "/static/js/main.js", "/static/css/style.css"} {
		data, err := request("GET", s.address+path, "", nil)
		if err != nil || len(data) == 0 {
			return fmt.Errorf("页面资源 %s：%v", path, err)
		}
	}
	check("页面与内嵌资源可访问")
	xls, err := sampleXLS()
	if err != nil {
		return err
	}
	zipData, err := samples(xls)
	if err != nil {
		return err
	}
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, err := form.CreateFormFile("file", "合成样本.zip")
	if err != nil {
		return err
	}
	if _, err = part.Write(zipData); err != nil {
		return err
	}
	if err = form.Close(); err != nil {
		return err
	}
	if _, err = request("POST", s.address+"/api/upload/zip", form.FormDataContentType(), &body); err != nil {
		return err
	}
	var status struct {
		IndexedFiles int `json:"indexed_files"`
		Job          struct {
			Running              bool `json:"running"`
			Step, Level, Message string
		}
	}
	waitForIndex := func() error {
		deadline := time.Now().Add(3 * time.Minute)
		for {
			data, err := request("GET", s.address+"/api/system/status", "", nil)
			if err != nil {
				return err
			}
			if err := json.Unmarshal(data, &status); err != nil {
				return err
			}
			if status.Job.Step == "error" {
				return fmt.Errorf("整理失败：%s", status.Job.Message)
			}
			if status.Job.Step == "finished" && !status.Job.Running {
				return nil
			}
			if time.Now().After(deadline) {
				return fmt.Errorf("整理进度超时：%s", status.Job.Message)
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	if err := waitForIndex(); err != nil {
		return err
	}
	if status.IndexedFiles != 2 || status.Job.Level != "warning" {
		return fmt.Errorf("正常文件或跳过计数异常：%+v", status)
	}
	check("递归 ZIP、真实 BIFF XLS 直接索引与坏文件跳过")
	search := func() error {
		data, err := request("POST", s.address+"/api/search", "application/json", strings.NewReader(`{"query":"WIN7-VERIFY-001\n001234"}`))
		if err != nil {
			return err
		}
		var results struct {
			TotalHits int `json:"total_hits"`
			Results   map[string][]struct {
				FilePath string `json:"file_path"`
			}
		}
		if err = json.Unmarshal(data, &results); err != nil {
			return err
		}
		if results.TotalHits != 2 || len(results.Results["WIN7-VERIFY-001"]) != 1 || len(results.Results["001234"]) != 1 {
			return fmt.Errorf("查询结果异常：%s", data)
		}
		for query, rows := range results.Results {
			path := rows[0].FilePath
			if !strings.Contains(path, "资料") && !strings.Contains(path, "旧版") {
				return fmt.Errorf("来源路径缺失：%s", path)
			}
			content, err := request("GET", s.address+"/api/download?path="+url.QueryEscape(path), "", nil)
			if err != nil || len(content) == 0 {
				return fmt.Errorf("下载来源文件失败：%v", err)
			}
			if query == "001234" && (!strings.EqualFold(filepath.Ext(path), ".xls") || !bytes.Equal(content, xls)) {
				return fmt.Errorf("旧版表搜索没有返回上传的 XLS 原件：%s", path)
			}
		}
		return nil
	}
	if err = search(); err != nil {
		return err
	}
	check("XLS/XLSX 精确搜索、来源路径与文件下载")
	s.stop()
	s = nil
	s, err = start(program, directory)
	if err != nil {
		return err
	}
	if err = search(); err != nil {
		return err
	}
	check("进程异常结束后重启，数据库及搜索结果恢复")
	if _, err := request("POST", s.address+"/api/system/rebuild", "", nil); err != nil {
		return err
	}
	if err := waitForIndex(); err != nil {
		return err
	}
	if status.IndexedFiles != 2 || !strings.Contains(status.Job.Message, "复用 2 个未变更文件") {
		return fmt.Errorf("重新整理未复用两份未变更的来源：%+v", status)
	}
	if err := search(); err != nil {
		return err
	}
	check("重新整理复用未变更索引，搜索结果相同")
	if _, err := request("POST", s.address+"/api/system/clear", "", nil); err != nil {
		return err
	}
	data, err := request("GET", s.address+"/api/system/status", "", nil)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, &status); err != nil {
		return err
	}
	entries, err := os.ReadDir(filepath.Join(directory, "files"))
	if err != nil {
		return err
	}
	if status.IndexedFiles != 0 || len(entries) != 0 {
		return fmt.Errorf("清空后仍有 %d 个索引文件和 %d 个资料目录条目", status.IndexedFiles, len(entries))
	}
	check("清空合成资料后文件和索引均已删除")
	return nil
}

func main() {
	name := "searchExcel"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	program := flag.String("program", name, "待测程序路径")
	destination := flag.String("report", "windows-check-report.json", "检查报告路径")
	showVersion := flag.Bool("version", false, "显示检查工具版本和发布状态")
	flag.Parse()
	if *showVersion {
		fmt.Printf("searchExcel-check %s (%s)\n", buildVersion, releaseStatus)
		return
	}
	started := time.Now()
	report := receipt{System: runtime.GOOS, Arch: runtime.GOARCH, Started: started.Format(time.RFC3339), Toolchain: runtime.Version()}
	if runtime.GOOS == "windows" {
		if version, err := exec.Command("cmd.exe", "/c", "ver").Output(); err == nil {
			report.System = strings.TrimSpace(string(version))
		}
	}
	path, err := filepath.Abs(*program)
	if err == nil {
		var data []byte
		data, err = os.ReadFile(path)
		if err == nil {
			report.ProgramSHA256 = fmt.Sprintf("%x", sha256.Sum256(data))
		}
	}
	if err == nil {
		err = verify(path, &report)
	}
	if err != nil {
		report.Error = err.Error()
		fmt.Println("未通过：", err)
	}
	report.Passed, report.Seconds = err == nil, time.Since(started).Seconds()
	data, _ := json.MarshalIndent(report, "", "  ")
	if writeErr := os.WriteFile(*destination, append(data, '\n'), 0600); writeErr != nil {
		fmt.Println("报告写入失败：", writeErr)
		os.Exit(1)
	}
	fmt.Println("报告已保存：", *destination)
	if !report.Passed {
		os.Exit(1)
	}
	fmt.Println("自动检查通过。浏览器操作、CSV 导出和 Ctrl+C 退出仍需人工验证。")
}
