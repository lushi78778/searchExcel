"use strict";
document.addEventListener("DOMContentLoaded", () => {
  if (window.searchExcelBrowserSupported === false) return;
  const $ = (id) => document.getElementById(id);
  const resultsPerPage = 20;
  let running = false,
    uploading = false,
    searching = false,
    lastJob,
    lastMessage = "",
    lastLogSeq = 0,
    resultGroups = [],
    resultPage = 1,
    resultPageCount = 1,
    lastSearchQuery = "",
    lastSearchOptions = { contains: false, ignoreCase: false },
    queryToken = 0;
  let serverWritable = true,
    lastStats = "尚未导入资料",
    polling = false,
    refreshAfterPoll = false,
    streaming = false,
    idleStatusTicks = 0;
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
    $("refreshBatchesButton").disabled = busy;
    $("searchButton").disabled = searching || uploading || running;
    if (document.querySelectorAll) {
      const buttons = document.querySelectorAll(".batch-delete");
      for (let i = 0; i < buttons.length; i++) buttons[i].disabled = busy;
    }
  }
  function log(message, type = "", timeText = "") {
    const box = $("logContainer");
    if (box.firstElementChild && box.firstElementChild.className === "muted") box.replaceChildren();
    const row = document.createElement("p");
    row.className = type;
    const stamp =
      timeText ||
      new Date().toLocaleTimeString("zh-CN", { hour12: false });
    row.textContent = stamp + " · " + message;
    box.append(row);
    while (box.children.length > 150) box.firstElementChild.remove();
    if (box.offsetParent !== null) box.scrollTop = box.scrollHeight;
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
        const headers = { "X-Requested-With": "searchExcel", ...(options.headers || {}) };
        response = await fetch(url, { ...options, headers, signal: controller.signal });
      } catch (err) {
        throw new Error(
          timedOut
            ? "请求等待超时，请稍后查看处理状态"
            : "连接中断，请检查服务是否启动。已接收的文件会继续在后台处理",
        );
      }
      let data;
      try {
        data = await response.json();
      } catch (err) {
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
    const prevUpdated = lastJob && lastJob.updated ? lastJob.updated : 0;
    if (!job || (job.updated || 0) < prevUpdated) return;
    if (lastJob && job.updated === lastJob.updated &&
        job.message === lastJob.message && job.step === lastJob.step &&
        job.level === lastJob.level && job.running === lastJob.running &&
        job.total === lastJob.total && job.processed === lastJob.processed) return;
    const wasRunning = running;
    running = !!job.running;
    lastJob = job;
    $("libraryStats").textContent = running ? "正在整理资料…" : lastStats;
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
      const isLoggable =
        !!job.level ||
        job.step === "preparing" ||
        job.step === "finished" ||
        job.step === "error";
      if (isLoggable && job.message && job.message !== lastMessage && (!job.updated || job.updated > lastLogSeq)) {
        log(job.message, job.step === "error" ? "error" : job.level === "warning" ? "warning" : "");
        lastMessage = job.message;
        if (job.updated) lastLogSeq = job.updated;
      }
    }
    lock();
    if (wasRunning && !running) {
      if (polling) refreshAfterPoll = true;
      else refresh();
      if ($("settingsPanel").open) loadBatches();
    }
  }
  async function loadBatches() {
    const box = $("batchList");
    if (!box) return;
    if (running || uploading) {
      box.replaceChildren();
      const tip = document.createElement("p");
      tip.className = "muted";
      tip.textContent = "正在处理任务，完成后自动刷新批次列表。";
      box.append(tip);
      return;
    }
    try {
      const data = await request("/api/system/batches", {}, 8000);
      const batches = Array.isArray(data.batches) ? data.batches : [];
      box.replaceChildren();
      if (!batches.length) {
        const empty = document.createElement("p");
        empty.className = "muted";
        empty.textContent = "暂无已导入批次。";
        box.append(empty);
        return;
      }
      for (const batch of batches) {
        const row = document.createElement("div");
        row.className = "batch-row";
        const info = document.createElement("div");
        info.className = "batch-info";
        const name = document.createElement("div");
        name.className = "batch-name";
        name.textContent = batch.name;
        const meta = document.createElement("div");
        meta.className = "batch-meta";
        meta.textContent =
          batch.files + " 个文件 · " + batch.rows + " 行 · " + batch.updated_at;
        info.append(name, meta);
        const del = document.createElement("button");
        del.className = "danger small batch-delete";
        del.type = "button";
        del.textContent = "删除批次";
        del.disabled = running || uploading;
        del.addEventListener("click", async () => {
          if (
            running ||
            uploading ||
            !confirm(
              "确定删除导入批次「" +
                batch.name +
                "」及其关联搜索索引吗？此操作无法撤销。",
            )
          )
            return;
          uploading = true;
          lock();
          try {
            const resp = await request("/api/system/batches/delete", {
              method: "POST",
              headers: { "Content-Type": "application/json" },
              body: JSON.stringify({ name: batch.name }),
            });
            queryToken++;
            status("managementStatus", resp.message, "success");
            await refresh();
          } catch (e) {
            status("managementStatus", e.message, "error");
          } finally {
            uploading = false;
            lock();
            loadBatches();
          }
        });
        row.append(info, del);
        box.append(row);
      }
    } catch (e) {
      box.replaceChildren();
      const tip = document.createElement("p");
      tip.className = "muted";
      tip.textContent = "批次列表读取失败，请点击刷新重试。";
      box.append(tip);
    }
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
      if (Array.isArray(data.logs)) {
        for (const entry of data.logs) {
          if ((entry.seq || 0) > lastLogSeq && entry.message) {
            log(
              entry.message,
              entry.level === "error" ? "error" : entry.level === "warning" ? "warning" : "",
              entry.time,
            );
            lastMessage = entry.message;
            lastLogSeq = entry.seq;
          }
        }
      }
      const prevUpdated = lastJob && lastJob.updated ? lastJob.updated : 0;
      if ((data.job.updated || 0) < prevUpdated) return;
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
      if (refreshAfterPoll) {
        refreshAfterPoll = false;
        refresh();
      }
    }
  }
  async function upload(file) {
    if (!file || running || uploading || !serverWritable) return;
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
    const text = String(value === undefined || value === null ? "" : value);
    if (!query) {
      td.textContent = text;
      return;
    }
    const { contains, ignoreCase } = lastSearchOptions;
    const trimmed = text.trim();
    const matchedExact = ignoreCase
      ? trimmed.toLowerCase() === query.toLowerCase()
      : trimmed === query;
    if (matchedExact) {
      const mark = document.createElement("mark");
      mark.textContent = text;
      td.append(mark);
      return;
    }
    if (contains) {
      const haystack = ignoreCase ? text.toLowerCase() : text;
      const needle = ignoreCase ? query.toLowerCase() : query;
      const idx = haystack.indexOf(needle);
      if (idx !== -1) {
        if (idx > 0) td.append(document.createTextNode ? document.createTextNode(text.slice(0, idx)) : text.slice(0, idx));
        const mark = document.createElement("mark");
        mark.textContent = text.slice(idx, idx + query.length);
        td.append(mark);
        if (idx + query.length < text.length) {
          const tail = text.slice(idx + query.length);
          td.append(document.createTextNode ? document.createTextNode(tail) : tail);
        }
        return;
      }
    }
    td.textContent = text;
  }
  function renderResultPage() {
    const box = $("resultsContainer");
    box.replaceChildren();
    const target = document.createDocumentFragment ? document.createDocumentFragment() : box;
    const start = (resultPage - 1) * resultsPerPage;
    const end = start + resultsPerPage;
    let offset = 0;
    for (const { query, items } of resultGroups) {
      const size = Math.max(1, items.length);
      const from = Math.max(0, start - offset);
      const to = Math.min(size, end - offset);
      offset += size;
      if (from >= to) continue;
      const title = document.createElement("h3");
      title.className = "result-group-title";
      title.textContent = query;
      const count = document.createElement("span");
      count.textContent = items.length
        ? "找到 " +
          items.length +
          " 条" +
          (items.length === 200
            ? "（每个关键词最多返回 200 条）"
            : "")
        : "未找到";
      title.append(count);
      target.append(title);
      if (!items.length) {
        const tip = document.createElement("p");
        tip.className = "no-result";
        tip.textContent = lastSearchOptions.contains
          ? "没有匹配的内容。请检查关键词是否正确，以及文件是否已处理完成。"
          : "没有匹配的整格内容。请检查关键词是否完整，或勾选“包含匹配”再试。";
        target.append(tip);
      }
      for (const item of items.slice(from, to)) {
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
        sheet.textContent =
          "工作表：" +
          item.sheet_name +
          (item.row_number ? " · 第 " + item.row_number + " 行" : "");
        const link = document.createElement("a");
        link.href = "/api/download?path=" + encodeURIComponent(item.file_path);
        link.textContent = "下载来源文件 ↓";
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
        target.append(card);
      }
    }
    if (target !== box) box.append(target);
    $("resultPager").hidden = resultPageCount <= 1;
    $("resultPageLabel").textContent = "第 " + resultPage + " / " + resultPageCount + " 页";
    $("resultPrevious").disabled = resultPage <= 1;
    $("resultNext").disabled = resultPage >= resultPageCount;
  }
  $("resultPrevious").addEventListener("click", () => {
    if (resultPage > 1) {
      resultPage--;
      renderResultPage();
    }
  });
  $("resultNext").addEventListener("click", () => {
    if (resultPage < resultPageCount) {
      resultPage++;
      renderResultPage();
    }
  });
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
    const contains = !!$("searchContains").checked;
    const ignoreCase = !!$("searchIgnoreCase").checked;
    const token = ++queryToken;
    searching = true;
    lock();
    status("searchStatus", "正在查找，请稍候…");
    try {
      const result = await request("/api/search", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          query: queries.join("\n"),
          contains,
          ignore_case: ignoreCase,
        }),
      });
      if (token !== queryToken) return;
      lastSearchQuery = queries.join("\n");
      lastSearchOptions = { contains, ignoreCase };
      resultGroups = queries.map((query) => ({
        query,
        items: Array.isArray(result.results[query]) ? result.results[query] : [],
      }));
      const missed = resultGroups.filter(({ items }) => !items.length).length;
      const matched = resultGroups.reduce((count, { items }) => count + items.length, 0);
      resultPage = 1;
      resultPageCount = Math.ceil((matched + missed) / resultsPerPage);
      renderResultPage();
      $("exportButton").hidden = matched === 0;
      $("exportXlsxButton").hidden = matched === 0;
      status(
        "searchStatus",
        "共 " +
          queries.length +
          " 个关键词，返回 " +
          matched +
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
      $("exportXlsxButton").hidden = true;
      $("resultPager").hidden = true;
      resultGroups = [];
      lastSearchQuery = "";
      resultPage = resultPageCount = 1;
      status("searchStatus", "");
      await refresh();
      if ($("settingsPanel").open) loadBatches();
    } catch (e) {
      status("managementStatus", e.message, "error");
    } finally {
      uploading = false;
      lock();
    }
  });
  $("refreshBatchesButton").addEventListener("click", loadBatches);
  const manageLink = $("manageLink");
  if (manageLink) manageLink.addEventListener("click", () => { $("settingsPanel").open = true; });
  $("settingsPanel").addEventListener("toggle", () => {
    if ($("settingsPanel").open) loadBatches();
  });
  // 为 CSV 中可能被识别为公式的内容加上文本前缀。
  $("exportButton").addEventListener("click", async () => {
    const button = $("exportButton");
    if (button.disabled) return;
    button.disabled = true;
    button.textContent = "正在生成 CSV…";
    const token = queryToken;
    const escape = (value) => {
      let s = String(value);
      if (/^[=+@\t\r-]/.test(s)) s = "'" + s;
      return '"' + s.replaceAll('"', '""') + '"';
    };
    try {
      const header = ["关键词", "文件路径", "工作表", "表头", "整行内容"];
      const parts = ["\uFEFF" + header.map(escape).join(",")];
      for (const { query, items } of resultGroups) {
        for (const item of items) {
          const row = [query, item.file_path, item.sheet_name,
            JSON.stringify(item.header), JSON.stringify(item.data_row)];
          parts.push("\r\n" + row.map(escape).join(","));
          if (parts.length % 100 === 0) {
            await new Promise((resolve) => setTimeout(resolve, 0));
            if (token !== queryToken) return;
          }
        }
      }
      const blob = new Blob(parts, { type: "text/csv;charset=utf-8;" });
      const url = URL.createObjectURL(blob),
        a = document.createElement("a");
      a.href = url;
      a.download = "搜表结果-" + new Date().toLocaleDateString("sv-SE") + ".csv";
      a.click();
      setTimeout(() => URL.revokeObjectURL(url), 1000);
    } catch (err) {
      status("searchStatus", "无法导出 CSV，请缩小查询范围后重试", "error");
    } finally {
      button.disabled = false;
      button.textContent = "导出结果 CSV";
    }
  });
  $("exportXlsxButton").addEventListener("click", async () => {
    const button = $("exportXlsxButton");
    if (button.disabled || !lastSearchQuery) return;
    button.disabled = true;
    button.textContent = "正在生成 Excel…";
    const controller = new AbortController();
    let timedOut = false;
    const timer = setTimeout(() => {
      timedOut = true;
      controller.abort();
    }, 5 * 60 * 1000);
    try {
      const response = await fetch("/api/search/export", {
        method: "POST",
        headers: {
          "Content-Type": "application/json",
          "X-Requested-With": "searchExcel",
        },
        body: JSON.stringify({
          query: lastSearchQuery,
          contains: lastSearchOptions.contains,
          ignore_case: lastSearchOptions.ignoreCase,
        }),
        signal: controller.signal,
      });
      if (!response.ok) {
        let msg = "导出 Excel 失败，请稍后重试";
        try {
          const data = await response.json();
          if (data && data.error) msg = data.error;
        } catch (err) {}
        throw new Error(msg);
      }
      const blob = await response.blob();
      const url = URL.createObjectURL(blob),
        a = document.createElement("a");
      a.href = url;
      a.download = "搜表结果-" + new Date().toLocaleDateString("sv-SE") + ".xlsx";
      a.click();
      setTimeout(() => URL.revokeObjectURL(url), 1000);
    } catch (err) {
      status(
        "searchStatus",
        timedOut ? "导出等待超时，请缩小查询范围后重试" : (err && err.message) || "无法导出 Excel，请稍后重试",
        "error",
      );
    } finally {
      clearTimeout(timer);
      button.disabled = false;
      button.textContent = "导出 Excel (.xlsx)";
    }
  });
  // 实时推送负责即时反馈，定时状态查询负责断线补偿。
  const stream = new EventSource("/api/system/progress");
  stream.onopen = () => {
    streaming = true;
    lastJob = undefined;
    idleStatusTicks = 0;
    refresh();
  };
  stream.onmessage = (e) => {
    try {
      renderJob(JSON.parse(e.data));
    } catch (err) {}
  };
  stream.onerror = () => {
    streaming = false;
    if (!document.hidden) refresh();
  };
  document.addEventListener("visibilitychange", () => {
    if (!document.hidden) refresh();
  });
  refresh();
  setInterval(() => {
    if (document.hidden) return;
    if (!streaming || ++idleStatusTicks >= 10) {
      idleStatusTicks = 0;
      refresh();
    }
  }, 3000);
});
