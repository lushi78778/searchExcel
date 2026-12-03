"use strict";
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { test } = require("node:test");

// 执行页面实际脚本，模拟选择、拖拽、状态刷新及断线，不访问用户资料。
function page() {
  const elements = new Map();
  function element() {
    return {
      listeners: {}, children: [], classList: { toggle() {}, add() {}, remove() {} },
      addEventListener(name, callback) { (this.listeners[name] ??= []).push(callback); },
      removeAttribute() {}, append(child) { this.children.push(child); },
      replaceChildren() { this.children = []; },
      fire(name, event) { return Promise.all((this.listeners[name] ?? []).map(fn => fn(event))); },
    };
  }
  let init, stream, finishUpload, postCount = 0;
  const timers = new Map();
  let nextTimer = 0;
  const get = id => {
    if (!elements.has(id)) elements.set(id, element());
    return elements.get(id);
  };
  const response = data => ({ ok: true, json: async () => data });
  vm.runInNewContext(fs.readFileSync(path.join(__dirname, "../../resources/static/js/main.js"), "utf8"), {
    document: {
      addEventListener(name, callback) { if (name === "DOMContentLoaded") init = callback; },
      getElementById: get, createElement: element,
    },
    fetch: async (url, options) => {
      if (options.method === "POST") {
        postCount++;
        return new Promise((resolve, reject) => {
          finishUpload = { resolve, reject };
          options.signal.addEventListener("abort", () => reject(Object.assign(new Error("aborted"), { name: "AbortError" })), { once: true });
        });
      }
      return response({ writable: true, xls_available: true, indexed_files: 0, job: { running: false } });
    },
    window: {}, AbortController, FormData: class { append() {} },
    EventSource: class { constructor() { stream = this; } },
    setInterval() {},
    setTimeout(callback, milliseconds) { timers.set(++nextTimer, { callback, milliseconds }); return nextTimer; },
    clearTimeout(id) { timers.delete(id); },
  });
  init();
  return { get, get stream() { return stream; }, get posts() { return postCount; },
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
