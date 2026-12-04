"use strict";
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { test } = require("node:test");
const script = fs.readFileSync(path.join(__dirname, "../../resources/static/js/compat.js"), "utf8");

test("缺少现代网页能力时显示中文提示并禁用操作", () => {
  const hint = { hidden: true, textContent: "", removeAttribute() {} };
  const controls = [{ disabled: false }, { disabled: false }];
  const window = {};
  vm.runInNewContext(script, { window, document: { getElementById: () => hint, querySelectorAll: () => controls } });
  assert.equal(window.searchExcelBrowserSupported, false);
  assert.equal(hint.hidden, false);
  assert.match(hint.textContent, /Chrome 109/);
  assert.ok(controls.every(control => control.disabled));
});

test("不支持 textContent 的旧浏览器仍显示升级提示", () => {
  const hint = { hidden: true, innerText: "", removeAttribute() {} };
  vm.runInNewContext(script, { window: {}, document: { getElementById: () => hint, querySelectorAll: () => [] } });
  assert.match(hint.innerText, /当前浏览器版本过旧/);
  assert.match(hint.innerText, /Firefox 115 ESR/);
});

test("支持的浏览器无需提供 AbortSignal.timeout 或 TimeoutError", () => {
  const window = { fetch() {}, AbortController, EventSource() {}, Promise, Set, Element: function () {} };
  window.Element.prototype.replaceChildren = function () {};
  vm.runInNewContext(script, { window });
  assert.equal(window.searchExcelBrowserSupported, true);
});

test("浏览器能力不足时主程序不发请求", () => {
  let init;
  vm.runInNewContext(fs.readFileSync(path.join(__dirname, "../../resources/static/js/main.js"), "utf8"), {
    window: { searchExcelBrowserSupported: false },
    document: { addEventListener(name, callback) { init = callback; } },
    fetch() { throw new Error("不应访问接口"); },
  });
  assert.doesNotThrow(init);
});

test("缺少原生 replaceChildren 与 replaceAll 的 Chromium 66~85 内核自动注入垫片并支持运行", () => {
  const window = { fetch() {}, AbortController, EventSource() {}, Promise, Set, Element: function () {} };
  const context = vm.createContext({ window });
  vm.runInContext("delete String.prototype.replaceAll;", context);
  vm.runInContext(script, context);
  assert.equal(window.searchExcelBrowserSupported, true);
  assert.equal(typeof window.Element.prototype.replaceChildren, "function");
  assert.equal(vm.runInContext('"a\\"b\\"c".replaceAll(\'"\', \'""\')', context), 'a""b""c');

  const mainSource = fs.readFileSync(path.join(__dirname, "../../resources/static/js/main.js"), "utf8");
  assert.equal(/\?\.|\?\?/.test(mainSource), false);
});
