;;(function() {
  'use strict';

  // The site owner configures these before the script loads, e.g.:
  //   <script>window.goal = { key: "SITE_API_KEY", url: "https://collector.example.com/api/hit" }</script>
  // Defaults assume same-origin self-host (collector at /api/hit, no key needed).
  window.goal = window.goal || {};
  window.goal.url = window.goal.url || "/api/hit";
  window.goal.key = window.goal.key || "";

  // The session cookie matches the server's (goal.SessionCookieName): a
  // visitor keeps one session id for as long as they browse with gaps under
  // 30 minutes. When the middleware is in front of the site it has already
  // set this cookie; on a static host the snippet mints one itself.
  var SESSION_COOKIE = "_goal_sid";
  var SESSION_SECONDS = 30 * 60;

  function readCookie(name) {
    var m = document.cookie.match(new RegExp("(?:^|; )" + name + "=([^;]+)"));
    return m ? decodeURIComponent(m[1]) : "";
  }

  function writeCookie(name, value, maxAge) {
    document.cookie = name + "=" + encodeURIComponent(value) +
      "; path=/; max-age=" + maxAge + "; SameSite=Lax" +
      (location.protocol === "https:" ? "; Secure" : "");
  }

  // randomID returns 32 hex chars from crypto.getRandomValues. Math.random is
  // not a good source for ids that end up as analytics keys; this is the same
  // shape as the server's NewVisitorID/NewSessionID.
  function randomID() {
    var bytes = new Uint8Array(16);
    if (window.crypto && window.crypto.getRandomValues) {
      window.crypto.getRandomValues(bytes);
    } else {
      for (var i = 0; i < bytes.length; i++) bytes[i] = Math.floor(Math.random() * 256);
    }
    var out = "";
    for (var j = 0; j < bytes.length; j++) {
      out += (bytes[j] < 16 ? "0" : "") + bytes[j].toString(16);
    }
    return out;
  }

  // sessionID returns the current session id, minting one (and starting the
  // 30-minute clock) when there is none. Every beacon refreshes the cookie's
  // expiry, which is what makes it a sliding window.
  function sessionID() {
    var id = readCookie(SESSION_COOKIE);
    if (!id) id = randomID();
    writeCookie(SESSION_COOKIE, id, SESSION_SECONDS);
    return id;
  }

  // Bot signals, mirroring zgo.at/isbot's BotJS* constants. These are the
  // automation globals only a scripted browser carries. We do NOT drop the
  // beacon when they match: the server has already recorded a hit for this
  // page view, and dropping the beacon would leave that hit's time_on_page
  // and viewport empty. Instead the beacon says is_bot=1 and the server ORs it
  // into its own user-agent/IP verdict.
  function isBot() {
    var w = window, d = document, n = navigator;
    if (n.webdriver) return true;
    if (w.callPhantom || w._phantom || w.phantom) return true;
    if (w.__nightmare) return true;
    if (d.__selenium_unwrapped || d.__webdriver_evaluate || d.__driver_evaluate ||
        d.__fxdriver_evaluate || d.__fxdriver_unwrapped) return true;
    if (w._Selenium_IDE_Recorder || w._selenium) return true;
    if (w.domAutomation || w.domAutomationController) return true;
    if (w.__playwright || w.__pw_manual || w.__puppeteer_evaluation_script__) return true;
    // ChromeDriver injects globals named cdc_<random> into the page.
    for (var k in w) {
      if (k.indexOf("cdc_") === 0 || k.indexOf("$cdc_") === 0) return true;
    }
    if (/HeadlessChrome/.test(n.userAgent)) return true;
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
  // GoalMiddleware — static hosts, Netlify, Vercel, or an SPA route change),
  // the caller mints an id and the beacon records the full hit by itself.
  function getHitID() {
    return readCookie("_goal_hit");
  }

  // --- Page views ---
  //
  // A page view is tracked as an object rather than a module-level timer:
  //   path, query   what was on screen
  //   title         captured when the view starts ('' = read at beacon time,
  //                 for SPA routes whose title the router sets after pushState)
  //   hitID         the server's hit id, or one we minted
  //   elapsed       visible ms accumulated before the last hide
  //   visibleSince  when the view last became visible (0 while hidden)
  //   sent          whether a beacon already reported this view
  //
  // Only *visible* time counts toward time_on_page: a tab left in the
  // background is not time on the page, and a bfcache restore must not
  // measure the hours the page spent frozen.

  function newPageView(path, query, title, hitID) {
    return {
      path: path,
      query: query,
      title: title,
      hitID: hitID || "",
      elapsed: 0,
      visibleSince: document.visibilityState === "hidden" ? 0 : Date.now(),
      sent: false,
    };
  }

  function visibleMs(view) {
    return view.elapsed + (view.visibleSince ? Date.now() - view.visibleSince : 0);
  }

  function pause(view) {
    if (view.visibleSince) {
      view.elapsed += Date.now() - view.visibleSince;
      view.visibleSince = 0;
    }
  }

  function resume(view) {
    // pageshow fires on ordinary loads too, including in a background tab:
    // only a visible page restarts the clock.
    if (document.visibilityState === "hidden") return;
    if (!view.visibleSince) view.visibleSince = Date.now();
    // A view that was reported on hide can be reported again after the tab
    // comes back, with the larger time on page.
    view.sent = false;
  }

  var current = newPageView(
    window.location.pathname,
    window.location.search,
    document.title,
    getHitID()
  );

  function buildParams(view) {
    var params = new URLSearchParams();
    params.set("hit_id", view.hitID);
    // The API key goes in the body, never the URL: a query-string key would
    // leak into access logs and Referer headers.
    if (window.goal.key) params.set("key", window.goal.key);
    params.set("title", view.title || document.title);
    params.set("time_on_page", visibleMs(view));
    params.set("width", window.screen.width);
    params.set("height", window.screen.height);
    params.set("device_pixel_ratio", window.devicePixelRatio || 1);
    params.set("path", view.path);
    params.set("query", view.query);
    params.set("session_id", sessionID());
    if (isBot()) params.set("is_bot", "1");
    return params;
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

  function recordView(view) {
    if (dntEnabled() || view.sent) return;
    view.sent = true;
    if (!view.hitID) view.hitID = randomID();
    sendBeacon(window.goal.url, buildParams(view));
  }

  // --- Lifecycle: beacon when the page is hidden or closed ---

  document.addEventListener("visibilitychange", function() {
    if (document.visibilityState === "hidden") {
      pause(current);
      recordView(current);
    } else {
      resume(current);
    }
  });

  // pagehide for browsers that don't emit visibilitychange on close.
  window.addEventListener("pagehide", function() {
    pause(current);
    recordView(current);
  }, { capture: true });

  // pageshow fires after a bfcache restore: the page is visible again and the
  // clock restarts from now, not from when the page was first opened.
  window.addEventListener("pageshow", function() {
    resume(current);
  });

  // --- SPA route changes ---
  //
  // pushState/replaceState/popstate change the URL without a page load, so
  // neither the middleware nor the lifecycle listeners above see it. We:
  //   1. report the view being left (its own path and title — the URL has
  //      already changed by now, so it must come from the view object, not
  //      window.location)
  //   2. start a new view for the new route, with a fresh hit id: the server
  //      never saw this route, so there is no hit for it to merge into.
  function onRouteChange() {
    var path = window.location.pathname;
    var query = window.location.search;
    if (path === current.path && query === current.query) return;

    // The router usually sets document.title after pushState, so the title
    // still on screen is the outgoing page's.
    if (!current.title) current.title = document.title;
    pause(current);
    recordView(current);

    current = newPageView(path, query, "", "");
  }

  var origPushState = history.pushState;
  history.pushState = function() {
    var ret = origPushState.apply(this, arguments);
    onRouteChange();
    return ret;
  };

  var origReplaceState = history.replaceState;
  history.replaceState = function() {
    var ret = origReplaceState.apply(this, arguments);
    onRouteChange();
    return ret;
  };

  window.addEventListener("popstate", onRouteChange);
})();
