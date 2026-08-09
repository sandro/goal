;(function() {
  'use strict';

  // The site owner configures these before the script loads, e.g.:
  //   <script>window.goal = { key: "SITE_API_KEY", url: "https://collector.example.com/api/hit" }</script>
  // Defaults assume same-origin self-host (collector at /api/hit, no key needed).
  window.goal = window.goal || {};
  window.goal.url = window.goal.url || "/api/hit";
  window.goal.key = window.goal.key || "";

  var loadedAt = Date.now();
  var sent = false;

  function randomString(n) {
    var chars = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789";
    var out = "";
    for (var i = 0; i < n; i++) {
      out += chars.charAt(Math.floor(Math.random() * chars.length));
    }
    return out;
  }

  function isBot() {
    var w = window, d = document;
    if (w.callPhantom || w._phantom || w.phantom) return true;
    if (w.__nightmare) return true;
    if (d.__selenium_unwrapped || d.__webdriver_evaluate || d.__driver_evaluate) return true;
    if (navigator.webdriver) return true;
    return false;
  }

  // Respect Do Not Track. If the user has DNT enabled (navigator.doNotTrack
  // is "1" or "yes"), skip all tracking. This is a hard opt-out — no hits
  // are recorded, no beacons are sent, no cookies are read.
  function dntEnabled() {
    var dnt = navigator.doNotTrack || window.doNotTrack || navigator.msDoNotTrack;
    return dnt === "1" || dnt === "yes";
  }

  // Read hit_id from the short-lived _goal_hit cookie set by the middleware.
  // JS can't read navigation response headers directly, so the server sets a
  // cookie with the hit_id. If absent (page wasn't served through
  // GoalMiddleware — static hosts, Netlify, Vercel), recordHit falls back to
  // a client-generated id and the beacon records the full hit by itself.
  function getHitID() {
    var m = document.cookie.match(/(?:^|; )_goal_hit=([^;]+)/);
    return m ? decodeURIComponent(m[1]) : "";
  }

  function buildParams(hitID) {
    var params = new URLSearchParams();
    params.set("hit_id", hitID);
    // The API key goes in the body, never the URL: a query-string key would
    // leak into access logs and Referer headers.
    if (window.goal.key) params.set("key", window.goal.key);
    params.set("title", document.title);
    params.set("time_on_page", Date.now() - loadedAt);
    params.set("width", window.screen.width);
    params.set("height", window.screen.height);
    params.set("device_pixel_ratio", window.devicePixelRatio || 1);
    params.set("path", window.location.pathname);
    params.set("query", window.location.search);
    return params;
  }

  function buildUrl() {
    return window.goal.url;
  }

  // sendBeacon is the preferred transport: fire-and-forget on unload, survives
  // page navigation. If unavailable (old browsers, or sendBeacon fails), fall
  // back to fetch with keepalive:true which has similar semantics.
  function sendBeacon(url, params) {
    if (navigator.sendBeacon) {
      try {
        if (navigator.sendBeacon(url, params)) return;
      } catch (e) {
        // sendBeacon can throw on cross-origin without CORS; fall through to fetch.
      }
    }
    // Fallback: fetch with keepalive for fire-and-forget on page unload.
    try {
      fetch(url, {
        method: "POST",
        body: params,
        keepalive: true,
        credentials: "include",
        headers: { "Content-Type": "application/x-www-form-urlencoded" },
      }).catch(function() {}); // swallow errors — beacon is best-effort
    } catch (e) {
      // fetch unavailable — nothing more we can do.
    }
  }

  function recordHit() {
    // sent guards against duplicate beacons: visibilitychange and pagehide
    // both fire on page close, and either alone is enough.
    if (sent || isBot() || dntEnabled()) return;
    sent = true;

    var hitID = getHitID() || randomString(10);

    sendBeacon(buildUrl(), buildParams(hitID));
  }

  // --- Page lifecycle: fire beacon when the page is hidden or closed ---

  // visibilitychange (modern browsers) — the page is being hidden or closed.
  // This is the primary signal.
  document.addEventListener("visibilitychange", function() {
    if (document.visibilityState === "hidden") {
      recordHit();
    }
  });

  // pagehide for older browsers that don't emit visibilitychange with
  // "hidden" on close. { capture: true } ensures it runs before bfcache restore.
  window.addEventListener("pagehide", function() {
    recordHit();
  }, { capture: true });

  // If the page is restored from bfcache it can be hidden/closed again, so
  // allow another beacon.
  window.addEventListener("pageshow", function() {
    sent = false;
  });

  // --- SPA route change detection ---
  // Single-page apps change routes via history.pushState/replaceState without
  // a full page load, so the middleware never sets a new _goal_hit cookie and
  // the lifecycle listeners above never fire. We patch history methods and
  // listen for popstate to detect client-side navigation, then:
  //   1. Send a beacon for the outgoing page (time_on_page since load/last route)
  //   2. Reset loadedAt so the next beacon measures time on the new page
  // The server-side middleware must also re-run for the new route to set a
  // fresh _goal_hit cookie — in most SPA setups this requires server-side
  // rendering or a dedicated tracking call. If the cookie isn't refreshed,
  // the beacon for the new route will use the old hit_id and update that hit
  // with the new path/title (via UpdateHit coalescing). This is acceptable
  // for analytics: the page change is still recorded.
  var lastRoute = window.location.pathname + window.location.search;

  function onRouteChange() {
    var current = window.location.pathname + window.location.search;
    if (current === lastRoute) return;
    // Fire beacon for the page being navigated away from.
    recordHit();
    // Allow the next route (or page close) to send its own beacon.
    sent = false;
    // Reset the timer for the new page.
    loadedAt = Date.now();
    lastRoute = current;
  }

  // Patch history.pushState — called by SPA routers on client-side navigation.
  var origPushState = history.pushState;
  history.pushState = function() {
    var ret = origPushState.apply(this, arguments);
    onRouteChange();
    return ret;
  };

  // Patch history.replaceState — some routers use this instead.
  var origReplaceState = history.replaceState;
  history.replaceState = function() {
    var ret = origReplaceState.apply(this, arguments);
    onRouteChange();
    return ret;
  };

  // popstate fires on back/forward navigation (including SPA route changes).
  window.addEventListener("popstate", onRouteChange);
})();