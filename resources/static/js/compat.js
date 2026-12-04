// 使用旧浏览器也能解析的语法，在功能不足时给出可见提示，并为 Chrome 66~85 内核补齐轻量垫片。
(function () {
  var supported = !!(
    window.fetch && window.AbortController && window.EventSource &&
    window.Promise && window.Set && window.Element
  );
  if (supported) {
    if (!window.Element.prototype.replaceChildren) {
      window.Element.prototype.replaceChildren = function () {
        while (this.firstChild) this.removeChild(this.firstChild);
        for (var j = 0; j < arguments.length; j++) {
          var node = arguments[j];
          this.appendChild(typeof node === "string" ? document.createTextNode(node) : node);
        }
      };
    }
    if (!String.prototype.replaceAll) {
      String.prototype.replaceAll = function (search, replacement) {
        if (search instanceof RegExp) return this.replace(search, replacement);
        return String(this).split(search).join(replacement);
      };
    }
  }
  window.searchExcelBrowserSupported = supported;
  if (supported) return;
  var hint = document.getElementById("browserHint");
  hint.hidden = false;
  hint.removeAttribute("hidden");
  var message = "当前浏览器版本过旧，暂时无法使用此页面。Windows 7 请使用 Firefox 115 ESR、Chrome 109 或 Chromium 66+ 内核双核浏览器极速模式，并复制程序窗口中的地址打开。暂不支持 Internet Explorer。";
  if ("textContent" in hint) hint.textContent = message;
  else hint.innerText = message;
  var controls = document.querySelectorAll("button, input, textarea");
  for (var i = 0; i < controls.length; i++) controls[i].disabled = true;
})();
