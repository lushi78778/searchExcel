// 使用旧浏览器也能解析的语法，在功能不足时给出可见提示。
(function () {
  var supported = !!(
    window.fetch && window.AbortController && window.EventSource &&
    window.Promise && window.Set && window.Element &&
    window.Element.prototype.replaceChildren && String.prototype.replaceAll
  );
  window.searchExcelBrowserSupported = supported;
  if (supported) return;
  var hint = document.getElementById("browserHint");
  hint.hidden = false;
  hint.removeAttribute("hidden");
  var message = "当前浏览器版本过旧，暂时无法使用此页面。Windows 7 请使用 Firefox 115 ESR、Chrome 109 或兼容浏览器，并复制程序窗口中的地址打开。暂不支持 Internet Explorer。";
  if ("textContent" in hint) hint.textContent = message;
  else hint.innerText = message;
  var controls = document.querySelectorAll("button, input, textarea");
  for (var i = 0; i < controls.length; i++) controls[i].disabled = true;
})();
