// backupload web UI: confirmation prompts, live job output, auto refresh.
// Loaded as an external file because the Content-Security-Policy forbids inline scripts.
// It contains no user-visible text: every message comes translated from the page
// (data-confirm, data-update-slow), so it works for every UI language.
(function () {
  "use strict";

  // Forms with data-confirm ask first; every form blocks double submits.
  document.addEventListener("submit", function (event) {
    var form = event.target;
    var message = form.getAttribute("data-confirm");
    if (message && !window.confirm(message)) {
      event.preventDefault();
      return;
    }
    var buttons = form.querySelectorAll("button");
    window.setTimeout(function () {
      buttons.forEach(function (button) { button.disabled = true; });
    }, 0);
  });

  function nearBottom(el) {
    return el.scrollHeight - el.scrollTop - el.clientHeight < 48;
  }
  function toBottom(el) {
    el.scrollTop = el.scrollHeight;
  }
  document.querySelectorAll("[data-scroll-bottom]").forEach(toBottom);

  // Job page: append new output until the job finishes, then reload for the final status.
  var log = document.querySelector("[data-job-output]");
  if (log) {
    var url = log.getAttribute("data-job-output");
    var offset = Number(log.getAttribute("data-offset")) || 0;
    var poll = function () {
      fetch(url + "?from=" + offset, { credentials: "same-origin", headers: { Accept: "application/json" } })
        .then(function (response) {
          if (response.status === 401) {
            window.location.href = "/login?next=" + encodeURIComponent(window.location.pathname);
            throw new Error("login required");
          }
          if (!response.ok) {
            throw new Error("HTTP " + response.status);
          }
          return response.json();
        })
        .then(function (data) {
          var stick = nearBottom(log);
          if (data.reset) {
            log.textContent = "";
          }
          if (data.text) {
            log.appendChild(document.createTextNode(data.text));
          }
          offset = data.next;
          if (stick) {
            toBottom(log);
          }
          if (data.finished) {
            window.location.reload();
            return;
          }
          window.setTimeout(poll, 1500);
        })
        .catch(function (error) {
          if (error.message !== "login required") {
            window.setTimeout(poll, 5000);
          }
        });
    };
    window.setTimeout(poll, 1000);
  }

  // Update banner: "×" hides it for that version (remembered in this browser).
  document.querySelectorAll("[data-dismiss-key]").forEach(function (banner) {
    var key = "backupload.dismissed." + banner.getAttribute("data-dismiss-key");
    try {
      if (window.localStorage.getItem(key)) {
        banner.hidden = true;
        return;
      }
    } catch (e) { /* storage disabled: the banner simply stays */ }
    var close = banner.querySelector("[data-dismiss]");
    if (close) {
      close.addEventListener("click", function () {
        banner.hidden = true;
        try { window.localStorage.setItem(key, "1"); } catch (e) { /* ignore */ }
      });
    }
  });

  // Upgrade in progress: follow /update/status. The server restarts into the
  // new version; requests fail meanwhile, so keep polling until it reports
  // the target version (or a failure), then reload.
  var upgrading = document.querySelector("[data-update-phase]");
  if (upgrading) {
    var target = (upgrading.getAttribute("data-update-target") || "").replace(/^v/, "");
    var label = upgrading.querySelector("[data-update-text]");
    var slowText = upgrading.getAttribute("data-update-slow") || "";
    var since = Date.now();
    var stop = {};
    var next = function () { window.setTimeout(check, 1000); };
    var check = function () {
      fetch("/update/status", { credentials: "same-origin", cache: "no-store", headers: { Accept: "application/json" } })
        .then(function (response) {
          if (response.status === 401) {
            window.location.href = "/login?next=" + encodeURIComponent(window.location.pathname + window.location.search);
            throw stop;
          }
          if (!response.ok) {
            throw new Error("HTTP " + response.status);
          }
          return response.json();
        })
        .then(function (status) {
          if (status.current === target || status.phase === "failed" || status.phase === "") {
            window.location.reload();
            return;
          }
          if (status.text && label) {
            label.textContent = status.text;
          }
          next();
        })
        .catch(function (error) {
          if (error === stop) {
            return;
          }
          if (Date.now() - since > 180000) {
            if (label && slowText) {
              label.textContent = slowText;
            }
            return;
          }
          next();
        });
    };
    next();
  }

  // Overview while a job runs: refresh so badges and counters follow along.
  if (document.querySelector("[data-refresh-while-running]")) {
    window.setTimeout(function () { window.location.reload(); }, 5000);
  }
})();
