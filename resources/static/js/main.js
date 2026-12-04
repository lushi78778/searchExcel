"use strict";
document.addEventListener("DOMContentLoaded", () => {
  if (window.searchExcelBrowserSupported === false) return;
  const $ = (id) => document.getElementById(id);
  let running = false,
    uploading = false,
    searching = false,
    lastUpdate = 0,
    lastMessage = "",
    exportRows = [],
    queryToken = 0;
  let serverWritable = true,
    lastStats = "尚未导入资料",
    polling = false;
  function status(id, message, type = "") {
    $(id).textContent = message;
    $(id).className = "status " + type;
  }
  // 上传和管理任务互斥，避免重复点击启动多个任务。
  function lock() {
    const busy = running || uploading;
    $("zipFileInput").disabled = busy || !serverWritable;
    $("dropzone").classList.toggle("busy", busy || !serverWritable);
    $("rebuildButton").disabled = busy;
    $("clearButton").disabled = busy;
    $("searchButton").disabled = searching || uploading || running;
  }
  function log(message, type = "") {
    const box = $("logContainer");
    if (box.firstElementChild?.className === "muted") box.replaceChildren();
    const row = document.createElement("p");
    row.className = type;
    row.textContent =
      new Date().toLocaleTimeString("zh-CN", { hour12: false }) +
      " · " +
      message;
    box.append(row);
    while (box.children.length > 150) box.firstElementChild.remove();
    box.scrollTop = box.scrollHeight;
  }
  // 统一处理接口错误，向用户提供可以采取行动的中文提示。
  async function request(url, options = {}, timeoutMs = 10 * 60 * 1000) {
    // 兼容旧系统浏览器；不依赖 AbortSignal.timeout，也不依赖其超时错误名称。
    const controller = new AbortController();
    let timedOut = false;
    const timer = setTimeout(() => {
      timedOut = true;
      controller.abort();
    }, timeoutMs);
    try {
      let response;
      try {
        response = await fetch(url, { ...options, signal: controller.signal });
      } catch {
        throw new Error(
          timedOut
            ? "请求等待超时，请稍后查看处理状态"
            : "连接中断，请检查服务是否启动。已接收的文件会继续在后台处理",
        );
      }
      let data;
      try {
        data = await response.json();
      } catch {
        throw new Error(
          timedOut
            ? "请求等待超时，请稍后查看处理状态"
            : "服务返回异常，请稍后重试或查看处理记录",
        );
      }
      if (!response.ok) throw new Error(data.error || "操作未完成，请稍后重试");
      return data;
    } finally {
      clearTimeout(timer);
    }
  }
  // 忽略过期快照，刷新页面或重新连接后仍能恢复当前进度。
  function renderJob(job) {
    if (!job || (job.updated && job.updated < lastUpdate)) return;
    const wasRunning = running;
    running = !!job.running;
    if (job.updated) lastUpdate = job.updated;
    $("jobProgress").hidden = !running && job.step !== "finished";
    if (job.step) {
      const pct =
        job.step === "finished"
          ? 100
          : job.total
            ? Math.round((job.processed / job.total) * 100)
            : null;
      if (pct === null) $("progressBar").removeAttribute("value");
      else $("progressBar").value = pct;
      $("progressPercent").textContent = pct === null ? "" : pct + "%";
      $("progressText").textContent = job.message || "正在处理…";
      status(
        "uploadStatus",
        job.message || "",
        job.step === "error"
          ? "error"
          : job.step === "finished"
            ? job.level === "warning" ? "warning" : "success"
            : "",
      );
      if (job.message && job.message !== lastMessage) {
        log(job.message, job.step === "error" ? "error" : job.level === "warning" ? "warning" : "");
        lastMessage = job.message;
      }
    }
    lock();
    if (wasRunning && !running) refresh();
  }
  async function refresh() {
    if (polling) return;
    polling = true;
    try {
      const data = await request("/api/system/status", {}, 8000);
      $("connectionStatus").textContent = "本地服务已连接";
      $("connectionStatus").className = "connection online";
      serverWritable = data.writable;
      const hints = [];
      if (!data.writable) hints.push(data.hint);
      if (!data.xls_available)
        hints.push(
          "旧版表格转换暂不可用，请检查服务状态。",
        );
      $("environmentHint").hidden = hints.length === 0;
      $("environmentHint").textContent = hints.join(" ");
      if (!data.job.running)
        lastStats = data.indexed_files
          ? data.indexed_files + " 个文件可搜索"
          : "尚未导入资料";
      $("libraryStats").textContent = data.job.running
        ? "正在整理资料…"
        : lastStats;
      renderJob(data.job);
      lock();
    } catch (e) {
      $("connectionStatus").textContent = "连接暂时中断，正在重试";
      $("connectionStatus").className = "connection offline";
    } finally {
      polling = false;
    }
  }
  async function upload(file) {
    if (!file || running || uploading) return;
    if (!/\.zip$/i.test(file.name)) {
      status(
        "uploadStatus",
        "请选择 ZIP 压缩包，请先将 Excel 文件或文件夹压缩为 ZIP。",
        "error",
      );
      return;
    }
    if (file.size > 512 * 1024 * 1024) {
      status("uploadStatus", "压缩包超过 512 MB，请拆成小包后上传。", "error");
      return;
    }
    uploading = true;
    lock();
    status("uploadStatus", "正在上传「" + file.name + "」，请保持页面打开…");
    $("jobProgress").hidden = false;
    $("progressBar").removeAttribute("value");
    $("progressText").textContent = "上传完成后将自动解压和整理";
    $("progressPercent").textContent = "";
    const body = new FormData();
    body.append("file", file);
    try {
      await request("/api/upload/zip", { method: "POST", body });
      await refresh();
    } catch (e) {
      status("uploadStatus", e.message, "error");
      log(e.message, "error");
      $("jobProgress").hidden = true;
    } finally {
      uploading = false;
      $("zipFileInput").value = "";
      lock();
    }
  }
  $("zipFileInput").addEventListener("change", (e) =>
    upload(e.target.files[0]),
  );
  const zone = $("dropzone");
  ["dragenter", "dragover"].forEach((name) =>
    zone.addEventListener(name, (e) => {
      e.preventDefault();
      zone.classList.add("dragover");
    }),
  );
  ["dragleave", "drop"].forEach((name) =>
    zone.addEventListener(name, (e) => {
      e.preventDefault();
      zone.classList.remove("dragover");
    }),
  );
  zone.addEventListener("drop", (e) => {
    if (e.dataTransfer.files.length !== 1) {
      status(
        "uploadStatus",
        "一次请选择一个 ZIP，多个文件可以放进同一个压缩包。",
        "error",
      );
      return;
    }
    upload(e.dataTransfer.files[0]);
  });
  // 只创建文本节点和高亮节点，表格内容不能被当作 HTML 执行。
  function markCell(td, value, query) {
    const text = String(value ?? "");
    const needle = query.toLocaleLowerCase();
    const lower = text.toLocaleLowerCase();
    let pos = 0,
      hit;
    while ((hit = lower.indexOf(needle, pos)) !== -1 && needle) {
      td.append(document.createTextNode(text.slice(pos, hit)));
      const mark = document.createElement("mark");
      mark.textContent = text.slice(hit, hit + query.length);
      td.append(mark);
      pos = hit + query.length;
    }
    td.append(document.createTextNode(text.slice(pos)));
  }
  function renderResults(results, queries) {
    const box = $("resultsContainer");
    box.replaceChildren();
    exportRows = [];
    for (const query of queries) {
      const items = Array.isArray(results[query]) ? results[query] : [];
      const title = document.createElement("h3");
      title.className = "result-group-title";
      title.textContent = query;
      const count = document.createElement("span");
      count.textContent = items.length
        ? "找到 " +
          items.length +
          " 条" +
          (items.length === 200
            ? "（最多展示 200 条，请使用更具体的关键词）"
            : "")
        : "未找到";
      title.append(count);
      box.append(title);
      if (!items.length) {
        const tip = document.createElement("p");
        tip.className = "no-result";
        tip.textContent =
          "没有匹配的整格内容。请检查关键词是否完整，以及文件是否已处理完成。";
        box.append(tip);
      }
      for (const item of items) {
        const card = document.createElement("article");
        card.className = "result-item";
        const source = document.createElement("div");
        source.className = "result-source";
        const name = document.createElement("span");
        name.className = "file-name";
        name.textContent = item.file_path.split(/[\\/]/).pop();
        name.title = item.file_path;
        const sheet = document.createElement("span");
        sheet.className = "muted";
        sheet.textContent = "工作表：" + item.sheet_name;
        const link = document.createElement("a");
        link.href = "/api/download?path=" + encodeURIComponent(item.file_path);
        link.textContent = "下载原文件 ↓";
        link.setAttribute("download", "");
        source.append(name, sheet, link);
        const path = document.createElement("div");
        path.className = "file-path";
        path.textContent = "文件路径：" + item.file_path;
        source.append(path);
        card.append(source);
        const wrap = document.createElement("div");
        wrap.className = "table-scroll";
        const table = document.createElement("table");
        table.className = "result-table";
        const thead = document.createElement("thead"),
          head = document.createElement("tr"),
          tbody = document.createElement("tbody"),
          row = document.createElement("tr");
        const width = Math.max(item.header.length, item.data_row.length);
        for (let i = 0; i < width; i++) {
          const th = document.createElement("th");
          th.textContent = item.header[i] || "第 " + (i + 1) + " 列";
          head.append(th);
          const td = document.createElement("td");
          markCell(td, item.data_row[i], query);
          row.append(td);
        }
        thead.append(head);
        tbody.append(row);
        table.append(thead, tbody);
        wrap.append(table);
        card.append(wrap);
        box.append(card);
        exportRows.push([
          query,
          item.file_path,
          item.sheet_name,
          JSON.stringify(item.header),
          JSON.stringify(item.data_row),
        ]);
      }
    }
    $("exportButton").hidden = exportRows.length === 0;
  }
  async function search() {
    if (searching || running || uploading) return;
    const queries = [
      ...new Set(
        $("searchInput")
          .value.split(/\r?\n/)
          .map((q) => q.trim())
          .filter(Boolean),
      ),
    ];
    if (!queries.length) {
      status("searchStatus", "先输入要查找的内容，每行一个关键词。", "error");
      $("searchInput").focus();
      return;
    }
    if (queries.length > 100) {
      status(
        "searchStatus",
        "一次最多搜索 100 个关键词，请分批查询。",
        "error",
      );
      return;
    }
    const token = ++queryToken;
    searching = true;
    lock();
    status("searchStatus", "正在查找，请稍候…");
    try {
      const result = await request("/api/search", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ query: queries.join("\n") }),
      });
      if (token !== queryToken) return;
      renderResults(result.results, queries);
      const missed = queries.filter((q) => {
        const items = result.results[q];
        return !Array.isArray(items) || items.length === 0;
      }).length;
      status(
        "searchStatus",
        "共 " +
          queries.length +
          " 个关键词，展示 " +
          result.total_hits +
          " 条结果" +
          (missed ? "，" + missed + " 个关键词未找到" : "") +
          "。",
        "success",
      );
    } catch (e) {
      status("searchStatus", e.message, "error");
    } finally {
      searching = false;
      lock();
    }
  }
  $("searchButton").addEventListener("click", search);
  $("searchInput").addEventListener("keydown", (e) => {
    if (e.key === "Enter" && (e.ctrlKey || e.metaKey)) {
      e.preventDefault();
      search();
    }
  });
  $("rebuildButton").addEventListener("click", async () => {
    if (
      running ||
      uploading ||
      !confirm("重新整理所有已上传的 Excel 文件？完成前保留原有搜索数据。")
    )
      return;
    uploading = true;
    lock();
    try {
      const data = await request("/api/system/rebuild", { method: "POST" });
      status("managementStatus", data.message);
      await refresh();
    } catch (e) {
      status("managementStatus", e.message, "error");
    } finally {
      uploading = false;
      lock();
    }
  });
  $("clearButton").addEventListener("click", async () => {
    if (
      running ||
      uploading ||
      !confirm(
        "此操作将永久删除全部已上传文件和搜索数据，无法恢复。确定清空吗？",
      )
    )
      return;
    if (prompt("为防止误删，请输入“清空”确认：") !== "清空") return;
    uploading = true;
    lock();
    try {
      const data = await request("/api/system/clear", { method: "POST" });
      queryToken++;
      status("managementStatus", data.message, "success");
      $("resultsContainer").replaceChildren();
      $("exportButton").hidden = true;
      exportRows = [];
      status("searchStatus", "");
      await refresh();
    } catch (e) {
      status("managementStatus", e.message, "error");
    } finally {
      uploading = false;
      lock();
    }
  });
  // 为 CSV 中可能被识别为公式的内容加上文本前缀。
  $("exportButton").addEventListener("click", () => {
    const escape = (value) => {
      let s = String(value);
      if (/^[=+@\t\r-]/.test(s)) s = "'" + s;
      return '"' + s.replaceAll('"', '""') + '"';
    };
    const rows = [
      ["关键词", "文件路径", "工作表", "表头", "整行内容"],
      ...exportRows,
    ];
    const blob = new Blob(
      ["\uFEFF" + rows.map((r) => r.map(escape).join(",")).join("\r\n")],
      { type: "text/csv;charset=utf-8;" },
    );
    const url = URL.createObjectURL(blob),
      a = document.createElement("a");
    a.href = url;
    a.download = "搜表结果-" + new Date().toLocaleDateString("sv-SE") + ".csv";
    a.click();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  });
  // 实时推送负责即时反馈，定时状态查询负责断线补偿。
  const stream = new EventSource("/api/system/progress");
  stream.onmessage = (e) => {
    try {
      renderJob(JSON.parse(e.data));
    } catch {}
  };
  stream.onerror = () => refresh();
  refresh();
  setInterval(refresh, 3000);
});
