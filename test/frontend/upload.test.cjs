"use strict";
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { test } = require("node:test");

// 执行页面实际脚本，模拟选择、拖拽、状态刷新及断线，不访问用户资料。
function page(searchResults = { total_hits: 0, results: {} }, statusPayload = null) {
  const elements = new Map();
  function element() {
    return {
      listeners: {}, children: [], classList: { toggle() {}, add() {}, remove() {} },
      addEventListener(name, callback) { (this.listeners[name] ??= []).push(callback); },
      removeAttribute() {}, setAttribute() {}, click() {}, append(...children) { this.children.push(...children); },
      replaceChildren() { this.children = []; },
      fire(name, event) { return Promise.all((this.listeners[name] ?? []).map(fn => fn(event))); },
    };
  }
  let init, stream, finishUpload, idlePoll, csv, postCount = 0, statusCount = 0;
  const documentEvents = {};
  const timers = new Map();
  let nextTimer = 0;
  const get = id => {
    if (!elements.has(id)) elements.set(id, element());
    return elements.get(id);
  };
  const response = data => ({ ok: true, json: async () => data });
  const document = {
    hidden: false,
    addEventListener(name, callback) { if (name === "DOMContentLoaded") init = callback; else documentEvents[name] = callback; },
    getElementById: get, createElement: element,
  };
  vm.runInNewContext(fs.readFileSync(path.join(__dirname, "../../resources/static/js/main.js"), "utf8"), {
    document,
    fetch: async (url, options) => {
      if (url === "/api/search") return response(searchResults);
      if (options.method === "POST") {
        postCount++;
        return new Promise((resolve, reject) => {
          finishUpload = { resolve, reject };
          options.signal.addEventListener("abort", () => reject(Object.assign(new Error("aborted"), { name: "AbortError" })), { once: true });
        });
      }
      statusCount++;
      return response(statusPayload ?? { writable: true, xls_available: true, indexed_files: 0, job: { running: false } });
    },
    window: {}, AbortController, FormData: class { append() {} },
    EventSource: class { constructor() { stream = this; } },
    Blob: class { constructor(parts) { csv = parts.join(""); } },
    URL: { createObjectURL() { return "blob:fixture"; }, revokeObjectURL() {} },
    setInterval(callback) { idlePoll = callback; },
    setTimeout(callback, milliseconds) { timers.set(++nextTimer, { callback, milliseconds }); return nextTimer; },
    clearTimeout(id) { timers.delete(id); },
  });
  init();
  return { get, get stream() { return stream; }, get posts() { return postCount; },
    get statusCalls() { return statusCount; }, get csv() { return csv; },
    poll() { idlePoll(); },
    visibility(hidden) { document.hidden = hidden; documentEvents.visibilitychange(); },
    complete() { finishUpload.resolve(response({})); },
    disconnect() { finishUpload.reject(new Error("connection reset")); },
    expire(milliseconds) {
      const [id, timer] = [...timers].find(([, timer]) => timer.milliseconds === milliseconds);
      timers.delete(id);
      timer.callback();
    },
    get timerCount() { return timers.size; },
  };
}
const tick = () => new Promise(resolve => setImmediate(resolve));
const file = { name: "合成样本.zip", size: 100 };

test("选择、拖拽与重复事件只提交一次，刷新状态不会重新上传", async () => {
  const p = page();
  await tick();
  const first = p.get("zipFileInput").fire("change", { target: { files: [file] } });
  await p.get("dropzone").fire("drop", { preventDefault() {}, dataTransfer: { files: [file] } });
  await p.get("zipFileInput").fire("change", { target: { files: [file] } });
  assert.equal(p.posts, 1);
  p.complete();
  await first;
  assert.equal(p.get("zipFileInput").value, "");
  p.stream.onerror();
  await tick();
  assert.equal(p.posts, 1);
});

test("上传连接中断后不自动重试", async () => {
  const p = page();
  await tick();
  const first = p.get("zipFileInput").fire("change", { target: { files: [file] } });
  p.disconnect();
  await first;
  p.stream.onerror();
  await tick();
  assert.equal(p.posts, 1);
  assert.equal(p.get("zipFileInput").value, "");
});

test("有文件跳过时显示警告完成，并恢复操作按钮", async () => {
  const p = page();
  await tick();
  const message = "处理完成：成功 2 个文件，跳过 1 个无法访问的文件";
  p.stream.onmessage({ data: JSON.stringify({ step: "finished", running: false, level: "warning", updated: 1, message }) });
  assert.equal(p.get("uploadStatus").className, "status warning");
  assert.equal(p.get("uploadStatus").textContent, message);
  assert.equal(p.get("searchButton").disabled, false);
  assert.equal(p.get("rebuildButton").disabled, false);
});

test("无需 AbortSignal.timeout，旧浏览器 AbortError 仍显示超时并释放按钮", async () => {
  const p = page();
  await tick();
  const upload = p.get("zipFileInput").fire("change", { target: { files: [file] } });
  p.expire(10 * 60 * 1000);
  await upload;
  assert.match(p.get("uploadStatus").textContent, /请求等待超时/);
  assert.equal(p.get("zipFileInput").disabled, false);
  assert.equal(p.posts, 1);
  assert.equal(p.timerCount, 0);
});

test("成功完成的请求清理超时计时器", async () => {
  const p = page();
  await tick();
  const upload = p.get("zipFileInput").fire("change", { target: { files: [file] } });
  p.complete();
  await upload;
  assert.equal(p.timerCount, 0);
});

test("无命中的对象属性名不会打断批量结果，命中的同名关键词仍可显示", async () => {
  const item = { file_path: "/tmp/fixture.xlsx", sheet_name: "Sheet1", header: ["名称"], data_row: ["toString"] };
  const p = page({ total_hits: 1, results: { toString: [item] } });
  p.get("searchInput").value = "constructor\ntoString\nhasOwnProperty";
  await p.get("searchButton").fire("click");
  assert.match(p.get("searchStatus").textContent, /返回 1 条结果，2 个关键词未找到/);
  assert.equal(p.get("resultsContainer").children.filter(child => child.className === "result-item").length, 1);
  assert.equal(p.get("exportButton").hidden, false);
});

test("分页只渲染当前页，CSV 包含未翻到的结果", async () => {
  const fixtures = Array.from({ length: 42 }, (_, i) => ({
    file_path: "/tmp/fixture-" + (i + 1) + ".xlsx", sheet_name: "Sheet1",
    header: ["编号", "说明"], data_row: ["001234", "样本 " + (i + 1)],
  }));
  const p = page({ total_hits: 42, results: { "001234": fixtures } });
  p.get("searchInput").value = "001234\n未命中";
  await p.get("searchButton").fire("click");
  const cards = () => p.get("resultsContainer").children.filter(child => child.className === "result-item");
  assert.equal(cards().length, 20);
  assert.equal(p.get("resultPageLabel").textContent, "第 1 / 3 页");
  assert.equal(p.get("resultPrevious").disabled, true);
  assert.equal(p.csv, undefined);
  await p.get("resultNext").fire("click");
  assert.equal(cards()[0].children[0].children[0].textContent, "fixture-21.xlsx");
  await p.get("resultNext").fire("click");
  assert.equal(cards().length, 2);
  assert.equal(p.get("resultNext").disabled, true);
  assert.ok(p.get("resultsContainer").children.some(child => child.className === "no-result"));
  await p.get("resultPrevious").fire("click");
  assert.equal(cards().length, 20);
  await p.get("exportButton").fire("click");
  assert.ok(p.csv.startsWith('\uFEFF"关键词"'));
  assert.equal(p.csv.split("\r\n").length, 43);
  assert.match(p.csv, /"001234","\/tmp\/fixture-42\.xlsx"/);
});

test("实时连接正常时降低轮询频率，失联和重新打开页面时补查", async () => {
  const p = page();
  await tick();
  p.stream.onopen();
  await tick();
  const onlineCalls = p.statusCalls;
  for (let i = 0; i < 9; i++) p.poll();
  assert.equal(p.statusCalls, onlineCalls);
  p.poll();
  await tick();
  assert.equal(p.statusCalls, onlineCalls + 1);
  p.stream.onerror();
  await tick();
  assert.equal(p.statusCalls, onlineCalls + 2);
  p.visibility(true);
  p.poll();
  assert.equal(p.statusCalls, onlineCalls + 2);
  p.visibility(false);
  await tick();
  assert.equal(p.statusCalls, onlineCalls + 3);
});

test("大量结果的导出分批生成并及时恢复按钮", async () => {
  const item = { file_path: "/tmp/fixture.xlsx", sheet_name: "Sheet1", header: ["编号"], data_row: ["001234"] };
  const p = page({ total_hits: 120, results: { "001234": Array.from({ length: 120 }, () => item) } });
  p.get("searchInput").value = "001234";
  await p.get("searchButton").fire("click");
  const button = p.get("exportButton");
  const exporting = button.fire("click");
  assert.equal(button.disabled, true);
  assert.match(button.textContent, /正在生成/);
  assert.equal(p.csv, undefined);
  p.expire(0);
  await exporting;
  assert.equal(button.disabled, false);
  assert.equal(p.csv.split("\r\n").length, 121);
});

test("刷新页面后从状态接口补齐跳过文件记录且不重复追加", async () => {
  const statusData = {
    writable: true,
    xls_available: true,
    indexed_files: 1,
    job: { step: "finished", running: false, level: "warning", updated: 103, message: "处理完成：成功 1 个文件，跳过 2 个文件" },
    logs: [
      { seq: 101, time: "12:00:01", level: "warning", message: "已跳过「坏表1.xls」：缺少 Workbook 数据流" },
      { seq: 102, time: "12:00:01", level: "warning", message: "已跳过「坏表2.xlsx」：无法解析表格" },
      { seq: 103, time: "12:00:02", level: "warning", message: "处理完成：成功 1 个文件，跳过 2 个文件" },
    ],
  };
  const p = page({ total_hits: 0, results: {} }, statusData);
  await tick();
  const logBox = p.get("logContainer");
  assert.equal(logBox.children.length, 3);
  assert.match(logBox.children[0].textContent, /坏表1\.xls/);
  assert.match(logBox.children[1].textContent, /坏表2\.xlsx/);
  p.stream.onmessage({ data: JSON.stringify(statusData.job) });
  p.stream.onerror();
  await tick();
  assert.equal(logBox.children.length, 3);
});

test("包含匹配与忽略大小写开关随搜索提交并安全高亮片段", async () => {
  const item = {
    file_path: "/tmp/fixture.xlsx",
    sheet_name: "Sheet1",
    row_number: 2,
    header: ["姓名", "编号"],
    data_row: ["张三（离职）", "ORD-AbC-01"],
  };
  let capturedBody;
  const elements = new Map();
  function element() {
    return {
      listeners: {}, children: [], classList: { toggle() {}, add() {}, remove() {} },
      addEventListener(name, callback) { (this.listeners[name] ??= []).push(callback); },
      removeAttribute() {}, setAttribute() {}, click() {}, append(...children) { this.children.push(...children); },
      replaceChildren() { this.children = []; },
      fire(name, event) { return Promise.all((this.listeners[name] ?? []).map(fn => fn(event))); },
    };
  }
  let init;
  const get = id => {
    if (!elements.has(id)) elements.set(id, element());
    return elements.get(id);
  };
  vm.runInNewContext(fs.readFileSync(path.join(__dirname, "../../resources/static/js/main.js"), "utf8"), {
    document: {
      hidden: false,
      addEventListener(name, callback) { if (name === "DOMContentLoaded") init = callback; },
      getElementById: get,
      createElement: element,
    },
    fetch: async (url, options) => {
      if (url === "/api/search") {
        capturedBody = JSON.parse(options.body);
        return { ok: true, json: async () => ({ total_hits: 1, results: { "ord-abc": [item] } }) };
      }
      return { ok: true, json: async () => ({ writable: true, xls_available: true, indexed_files: 1, job: { running: false } }) };
    },
    window: {}, AbortController, FormData: class { append() {} },
    EventSource: class {}, Blob: class {}, URL: { createObjectURL() { return ""; }, revokeObjectURL() {} },
    setInterval() {}, setTimeout() { return 1; }, clearTimeout() {},
  });
  init();
  await tick();
  get("searchInput").value = "ord-abc";
  get("searchContains").checked = true;
  get("searchIgnoreCase").checked = true;
  await get("searchButton").fire("click");
  assert.deepEqual(capturedBody, { query: "ord-abc", contains: true, ignore_case: true });
  const cards = get("resultsContainer").children.filter(child => child.className === "result-item");
  assert.equal(cards.length, 1);
  const rowCells = cards[0].children[1].children[0].children[1].children[0].children;
  assert.equal(rowCells[1].children.some(child => child && child.textContent === "ORD-AbC"), true);
});
