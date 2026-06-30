;(function() {
  'use strict';

  // The site owner configures these before the script loads, e.g.:
  //   <script>window.goal = { key: "SITE_API_KEY", url: "https://collector.example.com/api/hit" }</script>
  // Defaults assume same-origin self-host (collector at /api/hit, no key needed).
  window.goal = window.goal || {};
  window.goal.url = window.goal.url || "/api/hit";
  window.goal.key = window.goal.key || "";

  var loadedAt = Date.now();

  function isBot() {
    var w = window, d = document;
    if (w.callPhantom || w._phantom || w.phantom) return true;
    if (w.__nightmare) return true;
    if (d.__selenium_unwrapped || d.__webdriver_evaluate || d.__driver_evaluate) return true;
    if (navigator.webdriver) return true;
    return false;
  }

  // Read hit_id from the X-Goal-Hit response header set by the middleware.
  // If absent (e.g. the page wasn't served through GoalMiddleware), fall
  // back to a cookie set by a previous pageview. If still absent, skip
  // the beacon — there's nothing to update server-side.
  function getHitID() {
    // The middleware sets X-Goal-Hit on the document response. JS can't
    // read response headers of the navigation request directly, so the
    // server also sets a short-lived cookie with the hit_id. Read that.
    var m = document.cookie.match(/(?:^|; )_goal_hit=([^;]+)/);
    return m ? decodeURIComponent(m[1]) : "";
  }

  function recordHit() {
    if (isBot()) return;

    var hitID = getHitID();
    if (!hitID) return;

    // Fresh URLSearchParams per call so no stale fields leak between beacons.
    var params = new URLSearchParams();
    params.set("hit_id", hitID);
    params.set("title", document.title);
    params.set("time_on_page", Date.now() - loadedAt);
    params.set("width", window.screen.width);
    params.set("height", window.screen.height);
    params.set("device_pixel_ratio", window.devicePixelRatio || 1);
    params.set("path", window.location.pathname);
    params.set("query", window.location.search);

    var url = window.goal.url;
    if (window.goal.key) {
      url += (url.indexOf("?") === -1 ? "?" : "&") + "key=" + encodeURIComponent(window.goal.key);
    }

    // navigator.sendBeacon is designed for fire-and-forget on unload.
    // It sends as the beacon content type (text/plain by default); the
    // Go collector parses URLSearchParams from the form body.
    navigator.sendBeacon(url, params);
  }

  // Fire on visibilitychange (modern browsers) — the page is being
  // hidden or closed. This is the primary signal.
  document.addEventListener("visibilitychange", function() {
    if (document.visibilityState === "hidden") {
      recordHit();
    }
  });

  // Also fire on pagehide for older browsers that don't emit
  // visibilitychange with "hidden" on close. addEventListener with
  // { capture: true } ensures it runs before bfcache restore.
  window.addEventListener("pagehide", function() {
    recordHit();
  }, { capture: true });
})();