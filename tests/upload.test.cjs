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
  const get = id => {
    if (!elements.has(id)) elements.set(id, element());
    return elements.get(id);
  };
  const response = data => ({ ok: true, json: async () => data });
  vm.runInNewContext(fs.readFileSync(path.join(__dirname, "../web/static/js/main.js"), "utf8"), {
    document: {
      addEventListener(name, callback) { if (name === "DOMContentLoaded") init = callback; },
      getElementById: get, createElement: element,
    },
    fetch: async (url, options) => {
      if (options.method === "POST") {
        postCount++;
        return new Promise((resolve, reject) => { finishUpload = { resolve, reject }; });
      }
      return response({ writable: true, xls_available: true, indexed_files: 0, job: { running: false } });
    },
    AbortSignal, FormData: class { append() {} },
    EventSource: class { constructor() { stream = this; } },
    setInterval() {},
  });
  init();
  return { get, get stream() { return stream; }, get posts() { return postCount; },
    complete() { finishUpload.resolve(response({})); },
    disconnect() { finishUpload.reject(new Error("connection reset")); },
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
