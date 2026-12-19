// Goonsesh Server setup: sign in with goonsesh → choose the library → done.
// Talks only to this server's /goonsesh/setup/* endpoints (local network only). Signing in happens in
// the member's browser, on goonsesh as this computer serves it (http://localhost:9978): the account
// that connects this server is then the one signed in where the member uses goonsesh, and they sign
// in once. On this computer the server opens the browser (via /open) and this screen moves on when the
// server is connected; opened from another device (a NAS), the button goes there in this tab and the
// page sends the member back (return=).
(() => {
  "use strict";

  const $ = (id) => document.getElementById(id);
  const POLL_MS = 2000;

  let state = null;
  let mode = "";            // "" (the first question) | "have" (which library) | "address" (a Stash on another computer) | "stash" | "fresh"
  let chosen = false;       // back to the choice by hand: a found Stash is not offered again by itself
  let folders = [];         // chosen folders (fresh mode)
  let browsing = "";        // folder picker: current path
  let picking = "folder";   // what the picker is for: "folder" | "stash" | "moved"
  let pickingFor = "";      // "moved": the Stash folder a place is being chosen for
  let moved = {};           // Stash folder → where it is on this computer ("" = left out)
  let wrongPlace = {};      // Stash folder → the place chosen for it holds none of its videos
  let again = false;        // the library is set up, and the member sets it up again
  let againRuns = false;    // … and the server is at it
  let seenError = "";       // a setup that did not work, read already
  let asking = false;       // looking for the Stash at the typed address
  let needsKey = false;     // that Stash has a password
  let finishing = false;
  let waitingForBrowser = false;
  let view = "home";        // after setup: "home" | "settings"
  let settingsPage = "";    // the settings' page open: "" (the list) | "library" (> "folder") | "metadata" (> "database") | "screen" | "computer" | "account"
  let metadata = null;      // the Metadata page's state (GET metadata), loaded when it opens
  let mdAdding = "";        // a known database's id, or "other": whose form the "database" page shows
  let mdBusy = "";
  let checked = null;       // what the last look for a newer version found: { update, reached, installing }
  let checking = false;
  let screenState = null;   // the Screen settings (GET screen): fetched when the settings open
  let screenLoading = false;
  let wantSignIn = false;   // library step: the member wants another computer's library, which needs the account
  let libFolders = null;    // the settings' library folders (GET libfolders), loaded when they open
  let confirming = "";      // a button waiting for its second click: "disconnect" | "other:<id>" | "remove:<path>"
  let confirmTimer = 0;
  let stopping = false;
  let storageChoice = null;  // setup: the folder the library's files go to ({ path, free }), null = the default

  async function api(path, body) {
    const init = body === undefined
      ? { cache: "no-store" }
      : {
          method: "POST",
          cache: "no-store",
          // JSON + a custom header: a cross-site page cannot send this without a preflight,
          // which this server never answers for setup routes.
          headers: { "Content-Type": "application/json", "X-Goonsesh-Setup": "1" },
          body: JSON.stringify(body),
        };
    const response = await fetch(`/goonsesh/setup/${path}`, init);
    const data = await response.json().catch(() => ({}));
    if (!response.ok) {
      const failed = new Error(data.message || data.error || `HTTP ${response.status}`);
      failed.kind = data.kind || "";
      throw failed;
    }
    return data;
  }

  // goonsesh belongs in the member's own browser. The server opens it there when this window is on the
  // same computer; otherwise the page opens it itself.
  async function openExternal(target) {
    try {
      const result = await api("open", { target });
      if (!result.opened && result.url) window.open(result.url, "_blank", "noopener");
      return true;
    } catch (error) {
      return false;
    }
  }

  function show(screen) {
    document.querySelectorAll("[data-screen]").forEach((el) => {
      el.hidden = el.dataset.screen !== screen;
    });
  }

  // "offline": no connection at all. "unavailable": goonsesh answered, but could not open a sign-in
  // (for instance before the feature is live) — that is not the member's internet.
  const AGENT_ERRORS = {
    offline: "Can't reach goonsesh. Check your internet connection. Trying again…",
    unavailable: "goonsesh can't connect servers right now. Trying again in a moment…",
  };

  function text(id, value) {
    $(id).textContent = value;
  }

  function plural(n, one, many) {
    return `${n.toLocaleString()} ${n === 1 ? one : many}`;
  }

  // ---- rendering ---------------------------------------------------------

  function render() {
    if (!state) return show("loading");
    // "v0.31.1-180-g4cf1fa4c - Unofficial Build - <date>" → "v0.31.1-180"
    const version = (state.version || "").split(" ")[0].replace(/-g[0-9a-f]+$/, "");
    text("version", version ? `· ${version}` : "");

    $("open-settings").hidden = true;
    $("nav-back").hidden = true;
    // Setting up again goes on beside the library in use; this screen looks on until it is there.
    if (againRuns && !state.preparing && !finishing) {
      againRuns = false;
      if (!state.setupError) leaveAgain();
    }
    if (state.setupDone && state.preparing) return renderWorking();
    if (state.setupDone && !finishing && (again || noFolders())) return renderLibrary();
    // The library comes first (2026-12-01): folders or Stash need no account, and its scan runs
    // while the member connects it. Only another computer's library needs the account first.
    if (!state.setupDone || finishing) {
      if (state.job || state.settingUp || finishing) return renderWorking();
      if (wantSignIn && !state.connected) {
        $("nav-back").hidden = false;
        return renderConnect(false);
      }
      wantSignIn = false;
      return renderLibrary();
    }
    if (!state.connected) {
      // No way back from here: setting up is done. Another library is a link of its own (the wrong
      // folders are noticed while their scan runs); as a back arrow it led round in a circle.
      return renderConnect(true);
    }

    $("open-settings").hidden = false;
    $("nav-back").hidden = view !== "settings";
    return view === "settings" ? renderSettings() : renderHome();
  }

  // A library without a folder is not set up: the first question again (not while the settings are
  // open, and not where this window may not change it).
  function noFolders() {
    const home = state && state.setupDone ? state.home : null;
    return !!home && !home.folders && !home.libraryOf && !!state.canManage && view !== "settings";
  }

  function inSetup() {
    return !!state && (!state.setupDone || again || noFolders());
  }

  function startAgain() {
    again = true;
    mode = "";
    chosen = true;
    folders = [];
    moved = {};
    wrongPlace = {};
    view = "home";
    settingsPage = "";
    readError();
    loadLibFolders();
    refresh();
  }

  function leaveAgain() {
    again = false;
    mode = "";
    folders = [];
    moved = {};
    wrongPlace = {};
  }

  // What went wrong is read once the member goes on.
  function readError() {
    seenError = (state && state.setupError) || "";
    $("library-error").hidden = true;
  }

  // Signing in: before the library (for another computer's) or after it, with its scan beside.
  function renderConnect(afterSetup) {
    text("connect-title", afterSetup ? "Connect to goonsesh" : "Sign in with goonsesh");
    text("connect-text", afterSetup
      ? "Your library is set up on this computer. Sign in with goonsesh to see it in My Library: goonsesh opens in your browser, sign in there and click Connect."
      : "Use the account your other computer is connected to. This computer then plays its videos and keeps no library of its own. goonsesh opens in your browser: sign in there and click Connect.");
    $("connect-again").hidden = !afterSetup || !state.canManage;
    $("connect-text").hidden = waitingForBrowser;
    $("connect-waiting").hidden = !waitingForBrowser;
    $("signin").textContent = waitingForBrowser ? "Open it again" : "Sign in with goonsesh";
    $("signin").disabled = !state.connectURL;
    $("signin-other").hidden = !state.connectURL || !$("signin-copy").hidden;
    const failing = !!state.agentError && !state.connectURL;
    $("connect-error").hidden = !failing;
    if (failing) $("connect-error").textContent = AGENT_ERRORS[state.agentErrorKind] || AGENT_ERRORS.unavailable;
    const job = afterSetup ? state.job : null;
    $("connect-job").hidden = !job;
    if (job) {
      text("connect-job-text", jobText(job));
      bar("connect-job-bar", job.progress >= 0 ? job.progress : 0.04);
    }
    return show("connect");
  }

  // What runs, in a sentence. A library that was just brought over is there already, whatever still
  // runs: a bare "scanning" read as if every video were tagged from the start.
  function jobText(job) {
    const home = (state && state.home) || {};
    const count = (state && state.sceneCount) || 0;
    if (!home.broughtOver || !count) return job.description;
    const here = count === 1 ? "Your video and its tags are here." : `Your ${count.toLocaleString()} videos and tags are here.`;
    return `${here} ${job.description.startsWith("Looking for new") ? "Checking for new files." : job.description}`;
  }

  // Above the first question: what setting up again does to the library in use.
  function againNote() {
    if (!again && !noFolders()) return "";
    if (mode === "fresh") {
      const kept = new Set(folders);
      return (libFolders || []).some((folder) => !kept.has(folder.path))
        ? "Videos in folders you take out leave the library, with their tags. The files stay on the disk."
        : "";
    }
    return again && !noFolders() ? "The library you have now is kept until the new one is ready." : "";
  }

  function renderLibrary() {
    const redo = again || noFolders();
    text("library-title", redo && !noFolders() ? "Set up again" : "Your library");
    const note = againNote();
    text("again-note", note);
    $("again-note").hidden = !note;
    const failed = state.setupError && state.setupError !== seenError ? state.setupError : "";
    if (failed) {
      text("library-error", failed);
      $("library-error").hidden = false;
    }
    $("signed-in").hidden = !state.connected || redo;
    text("signed-in", state.ownerName ? `✓ Signed in as @${state.ownerName}` : "✓ Signed in");
    const stash = state.stash;
    // A Stash that was found is offered at once. Without one the member is asked first: the way to
    // bring a library over was a small link under the folder list, and nobody saw it.
    if (!mode && stash && !chosen && !redo) mode = "stash";
    // Signed in before there is a library: that was for another computer's, so back to that list.
    if (!mode && !chosen && !redo && state.connected) mode = "have";
    const locating = !$("browser").hidden;

    // Another computer of the member keeps a library: this one may use it instead of its own.
    const others = state.otherLibraries || [];
    // Not signed in yet: which other computers there are is goonsesh's to say.
    $("other-signin").hidden = redo || others.length > 0;
    $("other-signin-go").disabled = !!state.connected;
    text("other-signin-note", state.connected ? "None found on your account." : "Sign in and use its library here too.");
    renderOtherLibraries(redo ? [] : others);
    $("library-choice").hidden = mode !== "" || locating;
    $("library-have").hidden = mode !== "have" || locating;
    text("choice-question", redo ? "Start with folders or bring a library over?" : "Do you already use Stash or Goonsesh Server?");
    $("choice-note").hidden = redo;
    text("choose-fresh", redo ? "Choose folders" : "No, start fresh");
    text("choose-have", redo ? "Bring a library over" : "Yes, bring my library");
    $("address-step").hidden = mode !== "address";
    $("address-actions").hidden = mode !== "address";
    $("address-key-field").hidden = !needsKey;
    $("address-key-note").hidden = !needsKey;
    $("address-go").disabled = asking;
    text("address-go", asking ? "Looking for Stash…" : "Continue");
    // The folder picker has the page to itself: under the list it opened out of sight.
    $("stash-offer").hidden = mode !== "stash" || !stash || locating;
    $("stash-actions").hidden = mode !== "stash" || !stash || locating;
    $("folders-step").hidden = mode !== "fresh" || locating;
    $("folder-actions").hidden = mode !== "fresh" || locating;
    $("back-to-stash").hidden = !stash || redo;
    $("locate-stash").hidden = mode !== "stash" || !stash || stash.kind !== "stash" || locating;
    $("nav-back").hidden = !locating && mode === "" && !(again && !noFolders());
    $("open-settings").hidden = !noFolders() || mode !== "" || !state.connected || locating;
    // A Goonsesh Server folder (an earlier install, another computer) is used where it is.
    const server = !!stash && stash.kind === "goonsesh";
    const remote = !!stash && stash.kind === "remote";
    $("stash-moved-note").hidden = !remote;
    $("start-fresh").hidden = redo;
    text("stash-title", server ? "We found your Goonsesh Server library." : "We found your Stash library.");
    $("stash-copied").hidden = server;
    $("server-note").hidden = !server;
    text("use-stash", server ? "Use this library" : "Use my Stash library");

    if (stash) {
      const parts = [stash.location];
      if (stash.scenes >= 0) parts.push(plural(stash.scenes, "scene", "scenes"));
      parts.push(plural((stash.folders || []).length, "folder", "folders"));
      text("stash-meta", parts.join(" · "));
      renderMoved(stash);
    }
    renderFolders();
    renderStorageStep(locating, redo);
    show("library");
  }

  // The member's other computers, each a row of the list in place of the one to sign in with.
  function renderOtherLibraries(others) {
    const place = $("other-signin");
    const key = others.map((o) => `${o.id}:${o.name}`).join("|");
    if (place.dataset.key === key) return;
    place.dataset.key = key;
    place.parentNode.querySelectorAll("[data-other]").forEach((li) => li.remove());
    place.after(...others.map((other) => {
      const li = place.cloneNode(true);
      li.hidden = false;
      li.removeAttribute("id");
      li.querySelectorAll("[id]").forEach((el) => el.removeAttribute("id"));
      li.dataset.other = other.id;
      const label = li.querySelector("span");
      label.firstChild.textContent = `${other.name}'s library`;
      label.querySelector("small").textContent = "This computer then keeps no library of its own.";
      const button = li.querySelector("button");
      button.disabled = false;
      button.addEventListener("click", () => finish({ mode: "other", libraryOf: other.id }));
      return li;
    }));
  }

  // A Stash folder that is not on this computer under its name (Stash in a container, a drive that
  // is called something else here): the member says where it is, or leaves it out.
  function renderMoved(stash) {
    const missing = (stash.folders || []).filter((folder) => folder.missing);
    $("stash-moved").hidden = missing.length === 0;
    $("stash-missing").replaceChildren(...missing.map((folder) => {
      const li = document.createElement("li");
      const span = document.createElement("span");
      span.textContent = folder.path;
      const now = document.createElement("small");
      const place = moved[folder.path];
      now.textContent = place === undefined ? "Not found on this computer"
        : place === "" ? "Left out"
        : wrongPlace[folder.path] ? `Its videos are not in ${place}. Is that the right folder?`
        : `Here: ${place}`;
      now.classList.toggle("warn", !!place && !!wrongPlace[folder.path]);
      span.append(now);
      const choose = document.createElement("button");
      choose.type = "button";
      choose.className = "link";
      choose.textContent = place ? "Change" : "Choose";
      choose.addEventListener("click", () => openPicker("moved", folder.path));
      const skip = document.createElement("button");
      skip.type = "button";
      skip.className = "link";
      skip.textContent = "Leave out";
      skip.hidden = place === "";
      skip.addEventListener("click", () => { moved[folder.path] = ""; render(); });
      li.append(span, choose, skip);
      return li;
    }));
    const kept = (stash.folders || []).filter((folder) => !folder.missing || moved[folder.path]).length;
    $("use-stash").disabled = missing.some((folder) => moved[folder.path] === undefined) || (kept === 0 && stash.kind !== "goonsesh");
  }

  function renderFolders() {
    $("folders").replaceChildren(...folders.map((path, index) => {
      const li = document.createElement("li");
      const span = document.createElement("span");
      span.textContent = path;
      const remove = document.createElement("button");
      remove.type = "button";
      remove.className = "link";
      remove.textContent = "Remove";
      remove.addEventListener("click", () => {
        folders.splice(index, 1);
        render();
      });
      li.append(span, remove);
      return li;
    }));
    // First a folder, then what goes with it: the big button is the next thing to do.
    const none = folders.length === 0;
    $("folders").hidden = none;
    $("add-folder").hidden = none;
    $("photos-option").hidden = none;
    text("continue", none ? "Add a folder" : "Continue");
  }

  // ---- where the library's files go ----

  function gigabytes(bytes) {
    if (!(bytes >= 0)) return "";
    return bytes >= 1e12 ? `${(bytes / 1e12).toFixed(1)} TB` : `${Math.round(bytes / 1e9).toLocaleString()} GB`;
  }

  function placeText(place) {
    if (!place || !place.path) return "";
    const free = gigabytes(place.free);
    return free ? `${place.path} · ${free} free` : place.path;
  }

  // The setup: the files go to the data folder unless the member picks another place.
  function renderStorageStep(locating, redo) {
    const choosing = mode === "stash" || (mode === "fresh" && folders.length > 0);
    $("storage-step").hidden = !choosing || redo || locating || (mode === "stash" && !!state.stash && state.stash.kind === "goonsesh");
    // This computer's own choice (chosen here, not on goonsesh.com's connect page): only with a library.
    $("share-step").hidden = !choosing || redo || locating;
    text("storage-where", placeText(storageChoice || state.storage));
  }

  // The settings: where the files are, and moving them.
  function renderStorageSettings() {
    const storage = state.storage || {};
    const moving = !!storage.moving;
    let note = placeText(storage);
    if (moving) note = "Moving your files. My Library keeps working meanwhile.";
    else if (storage.error) {
      note = storage.error === "stopped"
        ? `Stopped. Your files stay in ${storage.path}.`
        : `Couldn't move them: ${storage.error} They stay in ${storage.path}.`;
    }
    text("set-storage-note", note);
    $("set-storage").hidden = !state.canManage;
    $("set-storage").disabled = moving;
    $("set-storage").textContent = moving ? "Moving…" : "Move";
  }

  function renderWorking() {
    const job = state.job;
    text("job-text", job ? job.description : "Getting things ready…");
    $("working-actions").hidden = finishing || !state || !state.canStop;
    $("working-stop").disabled = stopping;
    text("working-stop", stopping ? "Stopping…" : "Stop");
    const hasProgress = job && job.progress >= 0;
    $("job-bar").style.width = hasProgress ? `${Math.round(job.progress * 100)}%` : "8%";
    show("working");
  }

  // ---- after setup: home and settings --------------------------------------

  const shortVersion = (version) => (version || "").split(" ")[0];

  // "3 minutes ago", "in 20 minutes": the scheduler's times, as a person says them.
  function relative(iso) {
    if (!iso) return "";
    const seconds = Math.round((new Date(iso).getTime() - Date.now()) / 1000);
    const ahead = seconds > 0;
    const size = Math.abs(seconds);
    const amount = size < 90 ? "a minute"
      : size < 3600 ? `${Math.round(size / 60)} minutes`
      : size < 5400 ? "an hour"
      : size < 86400 ? `${Math.round(size / 3600)} hours`
      : `${Math.round(size / 86400)} days`;
    if (size < 45) return ahead ? "in a moment" : "just now";
    return ahead ? `in ${amount}` : `${amount} ago`;
  }

  function bar(id, fraction) {
    $(`${id}-wrap`).hidden = fraction === null;
    if (fraction !== null) $(id).style.width = `${Math.max(2, Math.round(fraction * 100))}%`;
  }

  const PROBLEMS = {
    ffmpeg: "Goonsesh Server is getting ffmpeg, the program that reads your videos. Scanning and playing work once it is there.",
  };

  // Files that need a look: a folder whose files can't be found (moved, a drive only partly there),
  // and videos that can't be read. Said on the home screen with what to do.
  function renderLooks(home) {
    const box = $("home-looks");
    const rows = [];
    (home.held || []).forEach((folder) => {
      const row = document.createElement("div");
      row.className = "notice notice--row";
      const say = document.createElement("span");
      say.textContent = `${folder.missing.toLocaleString()} of ${folder.total.toLocaleString()} files in “${folder.name}” can't be found. If the folder moved or a drive is not plugged in, they come back with the next scan.`;
      const what = `clean:${folder.path}`;
      const asking = confirming === what;
      const gone = document.createElement("button");
      gone.type = "button";
      gone.className = asking ? "pill pill--danger" : "pill";
      gone.textContent = asking ? "Remove them?" : "They're gone";
      gone.addEventListener("click", () => confirmOnce(what, async () => {
        try {
          await api("libfolders/clean", { path: folder.path });
        } catch (error) {
          say.textContent = error.message;
        }
        refresh();
      }));
      row.append(say, gone);
      rows.push(row);
    });
    const unreadable = home.unreadable || [];
    if (unreadable.length) {
      const row = document.createElement("p");
      row.className = "notice";
      const names = unreadable.slice(0, 3).map((video) => video.name).join(", ");
      const more = unreadable.length > 3 ? ` and ${(unreadable.length - 3).toLocaleString()} more` : "";
      row.textContent = `${unreadable.length === 1 ? "One video can't be read" : `${unreadable.length.toLocaleString()} videos can't be read`}: ${names}${more}. Usually a download that stopped halfway: download it again or delete it.`;
      rows.push(row);
    }
    box.replaceChildren(...rows);
    box.hidden = !rows.length;
  }

  // The https certificate (tlscert.go Status): nothing while goonsesh has not given this computer
  // names. Without one, videos still play over plain http; Chrome then plays fewer screens at once.
  function httpsLine(https) {
    if (!https) return null;
    if (https.state === "ok") return { text: "Secure connection (HTTPS) is on." };
    if (https.retryAt) {
      const day = new Date(https.retryAt).toLocaleDateString(undefined, { weekday: "long", day: "numeric", month: "long" });
      return { notice: true, text: `Secure connection (HTTPS) comes later: goonsesh's weekly limit for new certificates is reached. This computer gets one by ${day}. Until then videos play over a plain connection.` };
    }
    if (https.state === "failing") return { notice: true, text: "Secure connection (HTTPS) could not be set up yet. Videos play over a plain connection, the server tries again in a few hours." };
    return { text: "Setting up the secure connection (HTTPS)…" };
  }

  // Settings: the certificate and this computer's names, the names folded away (long, and only
  // needed to type one into a device by hand: goonsesh.com/tv finds them by itself).
  function renderHttpsSetting() {
    const https = state.https;
    $("set-https-row").hidden = !https;
    if (!https) return;
    const line = httpsLine(https);
    const until = https.state === "ok" && https.notAfter
      ? `On, valid until ${new Date(https.notAfter).toLocaleDateString(undefined, { day: "numeric", month: "long", year: "numeric" })}. Renews by itself.`
      : line.text;
    text("set-https-note", until);
    const addresses = state.httpsAddresses || [];
    $("set-https-more").hidden = !addresses.length;
    const list = $("set-https-list");
    list.textContent = "";
    for (const address of addresses) {
      const item = document.createElement("li");
      item.textContent = address;
      list.appendChild(item);
    }
  }

  function renderHome() {
    const home = state.home || {};
    const offline = !!state.agentError;
    $("home-status").classList.toggle("status--off", offline);
    text("home-status", offline
      ? "Running, but goonsesh can't be reached"
      : state.ownerName ? `Running, connected as @${state.ownerName}` : "Running and connected");

    const problem = (state.setupError && state.setupError !== seenError ? `Setting up didn't work, your library is as it was. ${state.setupError}` : "")
      || (home.problems || []).map((key) => PROBLEMS[key]).find(Boolean);
    $("home-problem").hidden = !problem;
    if (problem) text("home-problem", problem);

    const https = httpsLine(home.https);
    $("home-https").hidden = !https;
    $("home-https").className = https && https.notice ? "notice" : "text";
    if (https) text("home-https", https.text);

    const update = (checked && checked.update) || state.update;
    $("home-update").hidden = !update;
    if (update) {
      const installing = checked && checked.installing;
      text("home-update-text", installing
        ? `Installing version ${update.version}. Goonsesh Server restarts in a moment.`
        : `Version ${update.version} is out.`);
      $("home-install").hidden = !!installing;
      $("home-install").textContent = home.canSelfUpdate ? "Install" : "How to update";
    }

    renderLooks(home);

    // Set up to use another computer's library: nothing to count or scan here.
    const libraryOf = home.libraryOf || "";
    $("home-library-of").hidden = !libraryOf;
    $("home-library-facts").hidden = !!libraryOf;
    if (libraryOf) text("home-library-of", `This computer uses the library of ${libraryOf} and shows its photos on the screen.`);
    $("manage").hidden = !!libraryOf;
    $("scan-now").hidden = !!libraryOf;

    text("home-videos", (state.sceneCount || 0).toLocaleString());
    text("home-folders", (home.folders || 0).toLocaleString());
    text("home-last", home.lastScanAt ? relative(home.lastScanAt) : "Not yet");
    text("home-next", !home.autoScan ? "Automatic scans are off"
      : home.nextScanAt ? `Next ${relative(home.nextScanAt)}` : "");

    const job = state.job;
    text("home-job", job ? jobText(job)
      : home.stoppedAt ? "Stopped. Scan now starts it again."
      : "Nothing to do. New videos are picked up with the next scan.");
    $("home-stop").hidden = !job || !home.working;
    $("home-stop").disabled = stopping;
    $("home-stop").textContent = stopping ? "Stopping…" : "Stop";
    bar("home-job-bar", job ? (job.progress >= 0 ? job.progress : 0.04) : null);
    $("scan-now").disabled = !!job;
    $("scan-now").textContent = job ? "Working…" : "Scan now";

    // One "Right now": a scan or other job first, else recognising (hashing for goonsesh) while it has
    // work left or is paused, else nothing to do (not two blocks for one thing).
    // Videos and photos, one Pause for both (it holds every hash this computer makes for goonsesh).
    const paused = !!home.fingerprintsPaused;
    const working = (counts) => !!counts && counts.total > 0 && (counts.done < counts.total || paused);
    const videos = home.fingerprintsWanted && !libraryOf ? home.fingerprints : null;
    const photos = !libraryOf ? home.photoHashes : null;
    const videosWork = working(videos);
    const photosWork = working(photos);
    const hashing = videosWork || photosWork;
    $("home-now").hidden = !!libraryOf;
    $("home-job").parentNode.hidden = !job && !home.stoppedAt && hashing;
    $("home-hashes").hidden = !hashing;
    $("home-hashes-pause").textContent = paused ? "Resume" : "Pause";
    const count = (counts) => `${counts.done.toLocaleString()} of ${counts.total.toLocaleString()}`;
    $("home-hashes-text").hidden = !videosWork;
    $("home-hashes-bar-wrap").hidden = !videosWork;
    if (videosWork) {
      text("home-hashes-text", paused
        ? `Recognising your videos is paused. ${count(videos)} done.`
        : `Recognising your videos: ${count(videos)}. Runs quietly, a large library can take days.`);
      bar("home-hashes-bar", videos.done / videos.total);
    }
    $("home-photos-text").hidden = !photosWork;
    $("home-photos-bar-wrap").hidden = !photosWork;
    if (photosWork) {
      text("home-photos-text", paused
        ? `Recognising your photos is paused. ${count(photos)} done.`
        : `Recognising your photos: ${count(photos)}.`);
      bar("home-photos-bar", photos.done / photos.total);
    }
    show("home");
  }

  const LOW_RES_ABOUT = "Makes a 720p copy of every bigger video, so many play smoothly at once. Needs a lot more disk space and takes a while.";

  // What stands under the switch: what it does and costs while off; how far it is while on.
  function lowResNote(lowRes) {
    if (lowRes.on !== true) return LOW_RES_ABOUT;
    const done = lowRes.done || 0;
    const total = Math.max(lowRes.total || 0, done);
    const size = done > 0 ? `, ${lowRes.size}` : "";
    if (lowRes.full) return `${done} of ${total} videos${size}. Waiting: the drive is nearly full.`;
    if (total === 0) return "On. No video bigger than 720p yet.";
    if (done >= total) return `All ${total} videos${size}. Switch off to delete the copies.`;
    return `${done} of ${total} videos${size}. The rest is made in the background.`;
  }

  function renderSettings() {
    const home = state.home || {};
    text("set-account", state.ownerName ? `@${state.ownerName}` : "Connected");
    text("set-computer", state.serverName || "");
    text("set-tray", state.trayPlace || "menu bar");

    $("set-login-row").hidden = home.startAtLogin === undefined;
    $("set-login").checked = !!home.startAtLogin;
    $("set-scan").checked = !!home.autoScan;
    $("set-covers").checked = home.autoCovers !== false;
    $("set-covers-row").hidden = !!home.libraryOf;
    // Smaller copies for the Gooncave: off until switched on. On, the note says how far they are
    // and what they take.
    const lowRes = home.lowRes || {};
    $("set-lowres").checked = lowRes.on === true;
    $("set-lowres-row").hidden = !!home.libraryOf;
    text("set-lowres-note", lowResNote(lowRes));
    // GoonseshTV is on until switched off; a computer showing another one's library has none.
    $("set-tv").checked = home.tv !== false;
    $("set-tv-row").hidden = !!home.libraryOf;
    // GoonseshTV on the home network: off until switched on, and only with GoonseshTV on.
    const tvStreamOffered = !home.libraryOf && home.tv !== false;
    const tvStreaming = tvStreamOffered && home.tvStream === true && !!home.tvStreamUrl;
    $("set-tv-stream-row").hidden = !tvStreamOffered;
    $("set-tv-stream").checked = tvStreamOffered && home.tvStream === true;
    $("set-tv-stream-slot").hidden = !tvStreaming;
    if (tvStreaming && $("set-tv-stream-url").value !== home.tvStreamUrl) $("set-tv-stream-url").value = home.tvStreamUrl;
    // The channel list an IPTV app asks for (goonsesh_tv_stream.go goonseshTvStreamChannelList).
    const tvPlaylist = tvStreaming ? `${home.tvStreamUrl}/playlist.m3u` : "";
    if (tvStreaming && $("set-tv-playlist-url").value !== tvPlaylist) $("set-tv-playlist-url").value = tvPlaylist;
    // The channel a TV new to the stream starts on; each TV switches its own on goonsesh.
    const tvChannels = Array.isArray(home.tvChannels) ? home.tvChannels : [];
    $("set-tv-channel-row").hidden = !tvStreaming || tvChannels.length === 0;
    const channelSelect = $("set-tv-channel");
    if (document.activeElement !== channelSelect) {
      const wanted = tvChannels.map((ch) => ch.id + "\n" + ch.name).join("\n\n");
      if (channelSelect.dataset.channels !== wanted) {
        channelSelect.textContent = "";
        for (const ch of tvChannels) {
          const option = document.createElement("option");
          option.value = ch.id;
          option.textContent = ch.name;
          channelSelect.appendChild(option);
        }
        channelSelect.dataset.channels = wanted;
      }
      channelSelect.value = home.tvStreamChannel || "all";
    }
    // A computer that uses another one's library scans and hashes nothing.
    $("set-scan-row").hidden = !!home.libraryOf;
    $("set-hashes-row").hidden = !!home.libraryOf;
    text("set-scan-note", home.scanEveryMinutes > 0
      ? `Looks for new videos every ${home.scanEveryMinutes} minutes.`
      : "Looks for new videos by itself.");

    // "Share tags with the community": this computer's own switch (sharetags.go), only while the
    // feature is open to the member.
    const offered = !!home.shareTagsOffered;
    $("set-hashes-row").hidden = !!home.libraryOf || !offered;
    $("set-hashes").checked = !!home.shareTags;
    text("set-hashes-note", home.shareTags && home.fingerprintsPaused ? "Paused on this computer." : "");

    // The list, or one page of it.
    const pages = { folder: picking === "move" ? "Move library files" : "Add a folder", database: databaseTitle(), library: "Library", metadata: "Tags and metadata", screen: "Screen", computer: "This computer", account: "Account" };
    text("set-title", pages[settingsPage] || "Settings");
    $("set-menu").hidden = !!settingsPage;
    document.querySelectorAll(".set-page").forEach((page) => { page.hidden = page.dataset.page !== settingsPage; });
    $("set-menu-metadata-row").hidden = !!home.libraryOf;
    text("set-menu-library", home.libraryOf ? `Uses ${home.libraryOf}'s library` : "Folders, scans, library files");
    text("set-menu-account", state.ownerName ? `@${state.ownerName}` : "");
    renderMetadata();

    renderScreen();
    renderLibrarySettings();
    renderStorageSettings();
    $("set-disconnect").textContent = confirming === "disconnect" ? "Disconnect?" : "Disconnect";
    $("set-disconnect").classList.toggle("pill--danger", confirming === "disconnect");
    $("set-disconnect-note").hidden = confirming !== "disconnect";

    renderHttpsSetting();
    text("set-version", `Goonsesh Server ${shortVersion(state.version)}`);
    const update = (checked && checked.update) || state.update;
    $("set-check").disabled = checking;
    $("set-check").textContent = checking ? "Checking…" : "Check";
    let note = home.canSelfUpdate ? "Newer versions install themselves." : "";
    if (checked && !checked.reached) note = "goonsesh.com did not answer. Check your internet connection.";
    else if (checked && checked.installing) note = `Installing version ${update.version}. Goonsesh Server restarts in a moment.`;
    else if (update) note = `Version ${update.version} is out.`;
    else if (checked) note = "This is the newest version.";
    text("set-update-note", note);
    $("set-install").hidden = !update || !!(checked && checked.installing);
    $("set-install").textContent = home.canSelfUpdate ? "Install" : "How to update";
    $("set-check").hidden = !!update && !(checked && checked.installing);
    show("settings");
  }

  async function checkForUpdate(install) {
    checking = true;
    render();
    try {
      checked = await api("update", { install: !!install });
    } catch (error) {
      checked = { update: null, reached: false };
    }
    checking = false;
    render();
  }

  // Install: the app does it where it can; where it cannot, goonsesh as this computer serves it says how.
  function installUpdate() {
    if (state.home && state.home.canSelfUpdate) return checkForUpdate(true);
    return openExternal("update");
  }

  async function saveSetting(body, box) {
    $("set-error").hidden = true;
    try {
      await api("settings", body);
    } catch (error) {
      text("set-error", error.message);
      $("set-error").hidden = false;
      if (box) box.checked = !box.checked;
    }
    await refresh();
  }

  // ---- the settings' library: folders, or another computer's ----

  async function loadLibFolders() {
    try {
      const data = await api("libfolders");
      libFolders = data.library || [];
    } catch (error) {
      libFolders = null;
    }
    render();
  }

  // A button that does something lasting asks once more: the second click within a few seconds.
  function confirmOnce(what, run) {
    if (confirming === what) {
      confirming = "";
      clearTimeout(confirmTimer);
      run();
      return;
    }
    confirming = what;
    clearTimeout(confirmTimer);
    confirmTimer = setTimeout(() => { confirming = ""; render(); }, 5000);
    render();
  }

  function renderLibrarySettings() {
    const home = (state && state.home) || {};
    const libraryOf = home.libraryOf || "";
    $("set-library-of").hidden = !libraryOf;
    if (libraryOf) text("set-library-of", `This computer uses the library of ${libraryOf}, and GoonseshTV plays there. Add a folder to keep a library here too.`);

    const folders = libraryOf ? [] : (libFolders || []);
    const list = $("set-folders");
    const key = folders.map((f) => `${f.path}|${f.missing ? 1 : 0}|${f.photos ? 1 : 0}`).join(";") + `#${confirming}`;
    if (list.dataset.key !== key) {
      list.dataset.key = key;
      list.replaceChildren(...folders.map((folder) => {
        const li = document.createElement("li");
        const span = document.createElement("span");
        span.textContent = folder.name || folder.path;
        const small = document.createElement("small");
        small.textContent = folder.missing ? `${folder.path} (not found)` : folder.path;
        span.append(small);
        // Whether its pictures become galleries, and a scan of just this folder.
        const photos = document.createElement("label");
        photos.className = "folder-photos";
        const box = document.createElement("input");
        box.type = "checkbox";
        box.checked = !!folder.photos;
        box.addEventListener("change", async () => {
          try {
            await api("libfolders/settings", { path: folder.path, photos: box.checked });
          } catch (error) {
            box.checked = !box.checked;
            text("set-error", error.message);
            $("set-error").hidden = false;
          }
          loadLibFolders();
        });
        photos.append(box, " Photos too");
        span.append(photos);
        const scan = document.createElement("button");
        scan.type = "button";
        scan.className = "pill";
        scan.textContent = "Scan";
        scan.disabled = !!folder.missing || !!state.job;
        scan.addEventListener("click", async () => {
          try {
            await api("libfolders/scan", { path: folder.path });
          } catch (error) {
            text("set-error", error.message);
            $("set-error").hidden = false;
          }
          refresh();
        });
        const remove = document.createElement("button");
        remove.type = "button";
        const asking = confirming === `remove:${folder.path}`;
        remove.className = asking ? "pill pill--danger" : "pill";
        remove.textContent = asking ? "Remove?" : "Remove";
        remove.addEventListener("click", () => confirmOnce(`remove:${folder.path}`, async () => {
          try {
            await api("libfolders/delete", { path: folder.path });
          } catch (error) {
            text("set-error", error.message);
            $("set-error").hidden = false;
          }
          // The last one: the first question comes back.
          if ((libFolders || []).length <= 1) {
            view = "home";
            settingsPage = "";
            mode = "";
            chosen = true;
          }
          loadLibFolders();
          refresh();
        }));
        li.append(span, scan, remove);
        return li;
      }));
    }
    text("set-add-folder", libraryOf ? "Use folders on this computer" : "Add a folder");
    // A server without a window of its own: its folders are changed in Stash, behind its password.
    const manage = !!(state && state.canManage);
    $("set-folder-actions").hidden = !manage;
    $("set-nas-note").hidden = manage || !!libraryOf;
    $("set-again-row").hidden = !manage;
    $("set-disconnect").hidden = !manage;

    // Another computer of the member keeps a library: this one may use that one instead of its own.
    const sc = screenState;
    const others = ((sc && sc.sources) || []).filter((src) => src.library && !src.this);
    const other = !libraryOf && others.length === 1 ? others[0] : null;
    $("set-use-other").hidden = !other;
    if (other) {
      const what = `other:${other.id}`;
      $("set-use-other").textContent = confirming === what ? "Use it?" : `Use ${other.name}'s library`;
      $("set-use-other").classList.toggle("pill--danger", confirming === what);
      $("set-use-other").dataset.id = other.id;
      $("set-use-other-note").hidden = confirming !== what;
      text("set-use-other-note", `This computer then scans no folders and uses ${other.name}'s library, in My Library and on this screen. Nothing on the disk is touched.`);
    } else {
      $("set-use-other-note").hidden = true;
    }
  }

  // ---- Tags and metadata (here, no longer on goonsesh.com's computer page) ----

  async function loadMetadata() {
    try {
      metadata = await api("metadata");
    } catch (error) {
      metadata = null;
    }
    render();
  }

  function mdNote(message) {
    ["md-note", "md-form-note"].forEach((id) => {
      text(id, message);
      $(id).hidden = !message;
    });
  }

  function databaseTitle() {
    const offer = ((metadata && metadata.known) || []).find((known) => known.id === mdAdding);
    return offer ? `Add ${offer.name}` : "Add a database";
  }

  async function metadataPost(what, path, body, done) {
    mdBusy = what;
    mdNote("");
    renderMetadata();
    try {
      const answer = await api(path, body);
      if (answer && answer.sources) metadata = answer;
      if (done) done(answer);
    } catch (error) {
      mdNote(error.message || "Couldn't save that.");
    }
    mdBusy = "";
    renderMetadata();
  }

  function renderMetadata() {
    const view = metadata;
    const ready = !!view;
    $("md-automatic").disabled = !ready || !!mdBusy;
    $("md-filenames").disabled = !ready || !!mdBusy;
    $("md-lookup").disabled = !ready || !!mdBusy || !!(view && view.running);
    if (!ready) return;
    $("md-automatic").checked = !!view.automatic;
    $("md-filenames").checked = !!view.fileNames;
    text("md-lookup", view.running ? "Looking up…" : "Look up");
    const counts = view.counts || {};
    text("md-summary", counts.scenes && (counts.asked || counts.found)
      ? `${(counts.found || 0).toLocaleString()} of ${counts.scenes.toLocaleString()} videos found.`
      : "Asks again about every video.");

    const sources = view.sources || [];
    const list = $("md-sources");
    const key = sources.map((src) => src.endpoint).join(";") + `#${confirming}#${mdBusy}`;
    if (list.dataset.key !== key) {
      list.dataset.key = key;
      list.replaceChildren(...sources.map((source) => {
        const li = document.createElement("li");
        const span = document.createElement("span");
        span.textContent = source.name;
        const remove = document.createElement("button");
        remove.type = "button";
        const asking = confirming === `md:${source.endpoint}`;
        remove.className = asking ? "pill pill--danger" : "pill";
        remove.textContent = asking ? "Remove?" : "Remove";
        remove.disabled = !!mdBusy;
        remove.addEventListener("click", () => confirmOnce(`md:${source.endpoint}`, () =>
          metadataPost("remove", "metadata/sources/delete", { endpoint: source.endpoint })));
        li.append(span, remove);
        return li;
      }));
    }
    $("md-sources").hidden = sources.length === 0;

    const added = new Set(sources.map((src) => String(src.endpoint).toLowerCase()));
    const offers = (view.known || []).filter((known) => !added.has(String(known.endpoint).toLowerCase()));
    const box = $("md-offers");
    const offerKey = offers.map((o) => o.id).join(";");
    if (box.dataset.key !== offerKey) {
      box.dataset.key = offerKey;
      box.replaceChildren(...[...offers, { id: "other", name: "Another one" }].map((offer) => {
        const button = document.createElement("button");
        button.type = "button";
        button.className = "pill";
        button.textContent = `+ ${offer.name}`;
        button.addEventListener("click", () => {
          mdAdding = offer.id;
          $("md-endpoint").value = "";
          $("md-key").value = "";
          mdNote("");
          settingsPage = "database";
          render();
          (offer.id === "other" ? $("md-endpoint") : $("md-key")).focus();
        });
        return button;
      }));
    }
    const offer = offers.find((known) => known.id === mdAdding);
    $("md-endpoint-field").hidden = !!offer;
    text("md-key-label", offer ? `Your ${offer.name} key` : "Your key");
    $("md-site").hidden = !offer;
    if (offer) text("md-site", `On your account page at ${String(offer.site || "").replace(/^https:\/\//, "")}.`);
    $("md-add").disabled = mdBusy === "add";
    text("md-add", mdBusy === "add" ? "Trying the key…" : "Add");
  }

  // ---- Screen: library photos as background and in the screensaver ----
  // Everything about it is chosen here: when, which photos (names, shape, size),
  // from which computer, and whether galleries come in order. The server keeps the one copy
  // (goonsesh_screen.go).

  let screenLoadedAt = 0;

  async function loadScreen() {
    if (screenLoading) return;
    screenLoading = true;
    screenLoadedAt = Date.now();
    try {
      screenState = await api("screen");
    } catch (error) {
      screenState = null;
    }
    screenLoading = false;
    render();
  }

  const WALLPAPER_EVERY = [[1, "minute"], [5, "5 minutes"], [15, "15 minutes"], [30, "30 minutes"], [60, "hour"], [180, "3 hours"], [1440, "day"]];
  const SAVER_EVERY = [[3, "3 seconds"], [5, "5 seconds"], [8, "8 seconds"], [12, "12 seconds"], [20, "20 seconds"], [60, "minute"]];
  const SAVER_IDLE = [[1, "1 minute"], [2, "2 minutes"], [5, "5 minutes"], [10, "10 minutes"], [15, "15 minutes"], [30, "30 minutes"]];
  let screenBusy = false;

  function fillSelect(id, options, value) {
    const select = $(id);
    const key = options.map((o) => o[0]).join(",");
    if (select.dataset.key !== key) {
      select.dataset.key = key;
      select.replaceChildren(...options.map(([v, label]) => {
        const option = document.createElement("option");
        option.value = String(v);
        option.textContent = label;
        return option;
      }));
    }
    select.value = String(value);
  }

  async function saveScreen(change) {
    screenBusy = true;
    $("set-error").hidden = true;
    renderScreen();
    try {
      screenState = await api("screen", change);
    } catch (error) {
      text("set-error", error.message);
      $("set-error").hidden = false;
    }
    screenBusy = false;
    render();
  }

  function renderScreen() {
    const sc = screenState;
    const shown = !!(sc && sc.allowed && sc.screen && sc.support && (sc.support.wallpaper || sc.support.saver));
    $("set-menu-screen-row").hidden = !shown;
    if (!shown) return;
    const set = sc.settings || {};
    const support = sc.support || {};
    const photos = set.photos || {};
    const wallpaper = !!(set.wallpaper && support.wallpaper);
    const saver = !!(set.saver && support.saver);
    text("set-menu-screen", wallpaper && saver ? "Background and screensaver"
      : wallpaper ? "Background" : saver ? "Screensaver" : "Off");

    $("scr-wallpaper-row").hidden = !support.wallpaper;
    $("scr-wallpaper").checked = wallpaper;
    text("scr-wallpaper-note", wallpaper ? "Your own background comes back when this is off." : "");
    $("scr-per-screen-row").hidden = !wallpaper || !support.perScreen;
    $("scr-per-screen").checked = Boolean(set.perScreen);
    $("scr-wallpaper-every-row").hidden = !wallpaper;
    fillSelect("scr-wallpaper-every", WALLPAPER_EVERY, set.wallpaperEveryMinutes || 15);

    $("scr-saver-row").hidden = !support.saver;
    $("scr-saver").checked = saver;
    $("scr-saver-open").hidden = !saver || support.saverIdle !== "system";
    text("scr-saver-note", !saver ? ""
      : support.saverIdle === "system" ? "Pick Goonsesh once in the screensaver settings."
      : sc.saver && sc.saver.chosen === false ? "Another screensaver is chosen." : "");
    $("scr-saver-every-row").hidden = !saver;
    fillSelect("scr-saver-every", SAVER_EVERY, set.saverEverySeconds || 8);
    $("scr-saver-idle-row").hidden = !saver || support.saverIdle !== "here";
    fillSelect("scr-saver-idle", SAVER_IDLE, set.saverIdleMinutes || 5);

    const sources = (sc.sources || []).filter((row) => row.library || row.id === (set.source || ""));
    $("scr-source-row").hidden = sources.length < 2;
    fillSelect("scr-source", sources.map((row) => [row.id, row.this ? `${row.name} (this one)` : row.online ? row.name : `${row.name} (off)`]), set.source || "");

    ["scr-wallpaper", "scr-per-screen", "scr-wallpaper-every", "scr-next", "scr-saver", "scr-saver-every", "scr-saver-idle",
      "scr-source"].forEach((id) => { $(id).disabled = screenBusy; });

    renderFilter(photos, set.source || "");
    text("scr-count", sc.sourceAway ? `${sc.sourceName || "That computer"} is off. Its photos come back when it is on.`
      : typeof sc.count === "number" ? `${sc.count.toLocaleString()} ${sc.count === 1 ? "photo fits" : "photos fit"}.` : "");
  }

  // ---- Which photos: the same filter as goonsesh's (built like the website's
  // filter menu, not a new one). Like FeedFilterPanel there: a short list of
  // rows, each saying what is set; one opens at a time. Performers, studios and categories open on a
  // list to tick, most photo albums first with their counts and a search on top; quality, shape and
  // order are one of a few. The names come from the library the photos come from (screen/names asks
  // it, another computer's included).

  const SVG = (paths) => `<svg viewBox="0 0 24 24" width="1em" height="1em" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">${paths}</svg>`;
  const ICON = {
    user: SVG('<path d="M20 21v-2a4 4 0 0 0-4-4H8a4 4 0 0 0-4 4v2"/><circle cx="12" cy="7" r="4"/>'),
    film: SVG('<rect x="2" y="2" width="20" height="20" rx="2.18"/><path d="M7 2v20M17 2v20M2 12h20M2 7h5M2 17h5M17 17h5M17 7h5"/>'),
    tag: SVG('<path d="M20.59 13.41l-7.17 7.17a2 2 0 0 1-2.83 0L2 12V2h10l8.59 8.59a2 2 0 0 1 0 2.82z"/><path d="M7 7h.01"/>'),
    monitor: SVG('<rect x="2" y="3" width="20" height="14" rx="2"/><path d="M8 21h8M12 17v4"/>'),
    shape: SVG('<path d="M8 3H5a2 2 0 0 0-2 2v3m18 0V5a2 2 0 0 0-2-2h-3m0 18h3a2 2 0 0 0 2-2v-3M3 16v3a2 2 0 0 0 2 2h3"/>'),
    order: SVG('<path d="M16 3h5v5M4 20L21 3M21 16v5h-5M15 15l6 6M4 4l5 5"/>'),
    chevron: SVG('<path d="M6 9l6 6 6-6"/>'),
    check: SVG('<path d="M20 6L9 17l-5-5"/>'),
    search: SVG('<circle cx="11" cy="11" r="8"/><path d="M21 21l-4.35-4.35"/>'),
    x: SVG('<path d="M18 6L6 18M6 6l12 12"/>'),
  };
  const FILTER_NAMES = [
    { id: "performer", field: "performers", label: "Performers", noun: "performers", icon: ICON.user },
    { id: "studio", field: "studios", label: "Studios", noun: "studios", icon: ICON.film },
    { id: "tag", field: "tags", label: "Categories", noun: "categories", icon: ICON.tag },
  ];
  const FILTER_CHOICES = [
    { id: "quality", field: "quality", label: "Quality", icon: ICON.monitor, none: "any", fallback: "1080",
      options: [["any", "Any"], ["360", "360p"], ["480", "480p"], ["720", "720p"], ["1080", "1080p"], ["1440", "1440p"], ["2160", "4K"]],
      note: "Only photos at least this sharp." },
    { id: "shape", field: "orientation", label: "Shape", icon: ICON.shape, none: "any", fallback: "landscape",
      options: [["landscape", "Landscape"], ["portrait", "Portrait"], ["any", "Any"]],
      note: "Photos of another shape are skipped." },
    { id: "order", field: "order", label: "Order", icon: ICON.order, none: "random", fallback: "random",
      options: [["random", "Random photos"], ["galleries", "Galleries in order"]],
      note: "Galleries in order: a gallery that fits is picked at random and its photos come one after the other. Photos of another shape or quality are skipped." },
  ];
  const FILTER_PAGE = 24;

  let filterOpen = "";        // the open row: performer, studio, tag, quality, shape or order
  let filterQuery = "";       // the search in an open names row
  let filterFound = null;     // what the search found (null: no search)
  let filterLists = {};       // per kind of name: { items, page, hasMore, loading }, most albums first
  let filterFrom = null;      // the library the lists came from: new lists when it changes
  let filterSearchTimer = 0;
  let filterDom = null;

  const currentPhotos = () => ((screenState && screenState.settings && screenState.settings.photos) || {});
  const choiceValue = (def, photos) => {
    const value = String(photos[def.field] || def.fallback);
    return def.options.some(([key]) => key === value) ? value : def.fallback;
  };

  function el(tag, className, html) {
    const node = document.createElement(tag);
    if (className) node.className = className;
    if (html) node.innerHTML = html;
    return node;
  }

  // The rows are made once; each render only says what is set, so the search keeps its focus.
  function filterSection(def) {
    const wrap = el("div", "filter__section");
    const row = el("div", "filter__row");
    const main = el("button", "filter__rowMain");
    main.type = "button";
    const value = el("span", "filter__rowValue");
    const label = el("span", "filter__rowLabel");
    label.textContent = def.label;
    main.append(el("span", "filter__rowIcon", def.icon), label, value, el("span", "filter__rowChevron", ICON.chevron));
    main.addEventListener("click", () => openFilter(def.id));
    const clear = el("button", "filter__rowClear", ICON.x);
    clear.type = "button";
    clear.title = "Clear";
    clear.setAttribute("aria-label", `Clear ${def.label.toLowerCase()}`);
    clear.addEventListener("click", () => {
      const photos = currentPhotos();
      saveScreen({ photos: { ...photos, [def.field]: def.options ? def.none : [] } });
    });
    row.append(main, clear);
    const body = el("div", "filter__body");
    wrap.append(row, body);
    return { def, wrap, main, value, clear, body };
  }

  function buildFilter() {
    const box = $("scr-filter");
    const sections = {};
    FILTER_NAMES.forEach((def) => {
      const part = filterSection(def);
      const search = el("label", "filter__search");
      const input = el("input");
      input.type = "text";
      input.placeholder = `Search ${def.noun}…`;
      input.setAttribute("aria-label", `Search ${def.noun}`);
      input.autocomplete = "off";
      input.spellcheck = false;
      const wipe = el("button", "filter__searchClear", ICON.x);
      wipe.type = "button";
      wipe.setAttribute("aria-label", "Clear search");
      input.addEventListener("input", () => {
        filterQuery = input.value;
        clearTimeout(filterSearchTimer);
        filterSearchTimer = setTimeout(searchFilter, 220);
        renderScreen();
      });
      input.addEventListener("keydown", (event) => { if (event.key === "Escape") openFilter(def.id); });
      wipe.addEventListener("click", () => {
        input.value = "";
        filterQuery = "";
        filterFound = null;
        renderScreen();
        input.focus();
      });
      search.append(el("span", "filter__searchIcon", ICON.search), input, wipe);
      const list = el("div", "filter__options");
      part.body.append(search, list);
      Object.assign(part, { input, wipe, list });
      sections[def.id] = part;
    });
    FILTER_CHOICES.forEach((def) => {
      const part = filterSection(def);
      const segments = el("div", "filter__segments");
      segments.style.gridTemplateColumns = `repeat(${def.options.length}, 1fr)`;
      part.buttons = def.options.map(([key, text]) => {
        const button = el("button", "filter__rung");
        button.type = "button";
        button.textContent = text;
        button.addEventListener("click", () => saveScreen({ photos: { ...currentPhotos(), [def.field]: key } }));
        segments.append(button);
        return [key, button];
      });
      const note = el("p", "filter__note");
      note.textContent = def.note;
      part.body.append(segments, note);
      sections[def.id] = part;
    });
    const names = el("div", "filter__group");
    FILTER_NAMES.forEach((def) => names.append(sections[def.id].wrap));
    const choices = el("div", "filter__group");
    FILTER_CHOICES.forEach((def) => choices.append(sections[def.id].wrap));
    box.replaceChildren(names, choices);
    filterDom = sections;
  }

  function openFilter(id) {
    filterOpen = filterOpen === id ? "" : id;
    filterQuery = "";
    filterFound = null;
    clearTimeout(filterSearchTimer);
    const part = filterDom && filterDom[id];
    if (part && part.input) part.input.value = "";
    if (filterOpen && FILTER_NAMES.some((def) => def.id === filterOpen) && !filterLists[filterOpen]) loadFilterList(filterOpen, false);
    renderScreen();
    if (filterOpen && part && part.input) part.input.focus();
  }

  async function loadFilterList(kind, more) {
    const list = filterLists[kind] || { items: [], page: 0, hasMore: true, loading: false };
    if (list.loading || (more && !list.hasMore)) return;
    filterLists[kind] = list;
    list.loading = true;
    renderScreen();
    const page = more ? list.page + 1 : 1;
    try {
      const data = await api(`screen/names?${new URLSearchParams({ type: kind, page: String(page), per_page: String(FILTER_PAGE) })}`);
      if (filterLists[kind] !== list) return;
      list.items = more ? [...list.items, ...(data.items || [])] : (data.items || []);
      list.page = page;
      list.hasMore = !!data.hasMore;
      list.error = "";
    } catch (error) {
      list.error = error.message;
      list.hasMore = false;
    }
    list.loading = false;
    renderScreen();
  }

  async function searchFilter() {
    const kind = filterOpen;
    const query = filterQuery.trim();
    if (!query) {
      filterFound = null;
      renderScreen();
      return;
    }
    let found = [];
    try {
      const data = await api(`screen/names?${new URLSearchParams({ type: kind, q: query, per_page: String(FILTER_PAGE) })}`);
      found = data.items || [];
    } catch (error) { /* nothing found */ }
    if (filterOpen !== kind || filterQuery.trim() !== query) return;
    filterFound = found;
    renderScreen();
  }

  function toggleName(def, item) {
    const photos = currentPhotos();
    const chosen = photos[def.field] || [];
    const id = Number(item.id);
    const next = chosen.some((ref) => Number(ref.id) === id)
      ? chosen.filter((ref) => Number(ref.id) !== id)
      : [...chosen, { id, name: item.name }];
    saveScreen({ photos: { ...photos, [def.field]: next } });
  }

  function nameOption(def, item, on) {
    const button = el("button", on ? "filter__option is-on" : "filter__option");
    button.type = "button";
    button.setAttribute("aria-pressed", String(on));
    button.disabled = screenBusy;
    const name = el("span", "filter__optionName");
    name.textContent = item.name || `#${item.id}`;
    button.append(name);
    const count = Number(item.albums);
    if (count > 0) {
      const counted = el("span", "filter__optionCount");
      counted.textContent = count >= 1000 ? `${(count / 1000).toFixed(1).replace(/\.0$/, "")}k` : String(count);
      button.append(counted);
    }
    button.append(el("span", "filter__optionCheck", ICON.check));
    button.addEventListener("click", () => toggleName(def, item));
    return button;
  }

  function renderFilter(photos, from) {
    if (!filterDom) buildFilter();
    if (filterFrom !== from) {
      // Another library: its own names.
      filterFrom = from;
      filterLists = {};
      filterFound = null;
      if (FILTER_NAMES.some((def) => def.id === filterOpen)) loadFilterList(filterOpen, false);
    }
    FILTER_NAMES.forEach((def) => {
      const part = filterDom[def.id];
      const chosen = photos[def.field] || [];
      const open = filterOpen === def.id;
      part.wrap.classList.toggle("is-open", open);
      part.main.setAttribute("aria-expanded", String(open));
      const names = chosen.map((ref) => ref.name || `#${ref.id}`);
      part.value.textContent = names.length > 1 ? `${names[0]} +${names.length - 1}` : names[0] || "Any";
      part.value.classList.toggle("is-set", names.length > 0);
      part.clear.hidden = !names.length;
      part.clear.disabled = screenBusy;
      part.body.hidden = !open;
      if (!open) return;
      part.wipe.hidden = !filterQuery;
      const picked = new Set(chosen.map((ref) => Number(ref.id)));
      const rows = [];
      if (filterQuery.trim()) {
        if (filterFound === null) rows.push(el("p", "filter__empty", "…"));
        else if (!filterFound.length) rows.push(Object.assign(el("p", "filter__empty"), { textContent: "Nothing found." }));
        else filterFound.forEach((item) => rows.push(nameOption(def, item, picked.has(Number(item.id)))));
      } else {
        const list = filterLists[def.id] || { items: [], loading: true };
        // What is chosen first, then the rest by albums.
        chosen.forEach((ref) => rows.push(nameOption(def, ref, true)));
        list.items.filter((item) => !picked.has(Number(item.id))).forEach((item) => rows.push(nameOption(def, item, false)));
        if (list.loading) rows.push(el("p", "filter__empty", "…"));
        else if (list.error && !rows.length) rows.push(Object.assign(el("p", "filter__empty"), { textContent: list.error }));
        else if (!rows.length) rows.push(Object.assign(el("p", "filter__empty"), { textContent: `No photo album has ${def.noun} yet.` }));
        else if (list.hasMore) {
          const more = el("button", "filter__more");
          more.type = "button";
          more.textContent = "Show more";
          more.addEventListener("click", () => loadFilterList(def.id, true));
          rows.push(more);
        }
      }
      // Keep the list where it was scrolled to.
      const top = part.list.scrollTop;
      part.list.replaceChildren(...rows);
      part.list.scrollTop = top;
    });
    FILTER_CHOICES.forEach((def) => {
      const part = filterDom[def.id];
      const value = choiceValue(def, photos);
      const open = filterOpen === def.id;
      part.wrap.classList.toggle("is-open", open);
      part.main.setAttribute("aria-expanded", String(open));
      part.value.textContent = (def.options.find(([key]) => key === value) || [value, value])[1];
      part.value.classList.toggle("is-set", value !== def.none);
      // Order has no "nothing set": random is a choice too.
      part.clear.hidden = def.id === "order" || value === def.none;
      part.clear.disabled = screenBusy;
      part.body.hidden = !open;
      part.buttons.forEach(([key, button]) => {
        button.classList.toggle("is-on", key === value);
        button.setAttribute("aria-pressed", String(key === value));
        button.disabled = screenBusy;
      });
    });
  }

  // ---- folder picker -----------------------------------------------------

  const PICKER_PURPOSE = {
    settings: "Choose a folder with your videos and photos.",
    folder: "Choose a folder with your videos and photos.",
    stash: "Choose the folder that holds Stash's config.yml. Where Stash keeps it:",
    server: "Choose your Goonsesh Server folder. It is used where it is.",
    moved: "",
    storage: "Pick a drive or folder with space. A Goonsesh Server folder goes in it.",
    move: "Pick a drive or folder with space. A Goonsesh Server folder goes in it.",
  };

  // The one folder picker: in the setup's library step, or on a page of its own in the settings.
  function placePicker(purpose) {
    const slot = purpose === "settings" || purpose === "move" ? $("set-picker-slot") : null;
    const home = slot || $("locate-stash").parentNode;
    const picker = $("browser");
    if (picker.parentNode !== home) {
      if (slot) home.append(picker);
      else home.insertBefore(picker, $("locate-stash"));
    }
    if (slot) settingsPage = "folder";
  }

  function pickerError() {
    return picking === "settings" || picking === "move" ? "set-error" : "library-error";
  }

  // The title of the system's folder dialog, by what the folder is for.
  function pickTitle(purpose) {
    switch (purpose) {
      case "stash": return "Choose your Stash folder";
      case "server": return "Choose your Goonsesh Server folder";
      case "storage":
      case "move": return "Choose where your library's files go";
      case "moved": return `Where is ${pickingFor} on this computer?`;
      default: return "Choose a folder with your videos and photos";
    }
  }

  // In the app: the system's own dialog (Finder, Explorer, the Linux file chooser). A browser tab
  // keeps the list below: its folders are on the server's computer.
  async function pickNative(purpose) {
    let result;
    try {
      result = await api("pick", { title: pickTitle(purpose), hidden: purpose === "stash" });
    } catch (error) {
      text(pickerError(), error.message);
      $(pickerError()).hidden = false;
      return;
    }
    if (!result || !result.path) return; // cancelled
    browsing = result.path;
    await choose();
  }

  function openPicker(purpose, forFolder) {
    picking = purpose;
    pickingFor = forFolder || "";
    if (state && state.canPick) {
      $(pickerError()).hidden = true;
      pickNative(purpose);
      return;
    }
    placePicker(purpose);
    const hint = purpose === "moved" ? `Where is ${pickingFor} on this computer?` : PICKER_PURPOSE[purpose];
    text("browser-purpose", hint);
    $("browser-purpose").hidden = !hint;
    $("stash-places").hidden = purpose !== "stash";
    $("browser").hidden = false;
    $("library-error").hidden = true;
    render();
    browse(browsing);
  }

  function closePicker() {
    $("browser").hidden = true;
    if (settingsPage === "folder") settingsPage = "library";
    render();
  }

  async function browse(path) {
    try {
      const data = await api(`folders?path=${encodeURIComponent(path || "")}`);
      $(pickerError()).hidden = true;
      $("browser-input").value = "";
      browsing = data.path;
      // One line: a long path keeps its end — the folder you are in — and loses its start.
      // Its own name: a second `path` in this block would hide the argument above from the request.
      const shown = data.path || "This computer";
      text("browser-path", shown.length > 44 ? `…${shown.slice(-43)}` : shown);
      $("browser-path").title = data.path || "";
      $("browser-up").hidden = !data.path;
      $("browser-up").dataset.parent = data.parent || "";
      $("browser-choose").disabled = !data.path;
      const list = $("browser-list");
      if (!(data.folders || []).length) {
        const empty = document.createElement("li");
        empty.className = "picker__empty";
        empty.textContent = "No folders in here.";
        list.replaceChildren(empty);
        return;
      }
      list.replaceChildren(...(data.folders || []).map((folder) => {
        const li = document.createElement("li");
        const button = document.createElement("button");
        button.type = "button";
        button.textContent = folder.name;
        button.addEventListener("click", () => browse(folder.path));
        li.append(button);
        return li;
      }));
    } catch (error) {
      text(pickerError(), `Couldn't open that folder: ${error.message}`);
      $(pickerError()).hidden = false;
    }
  }

  // ---- actions -----------------------------------------------------------

  async function signIn(event) {
    event.preventDefault();
    if (!state || !state.connectURL) return;
    $("connect-error").hidden = true;

    // Sign in on goonsesh as this computer serves it, which sends you back here.
    const here = () => {
      const back = `${window.location.origin}/goonsesh/setup`;
      window.location.assign(`${state.connectURL}&return=${encodeURIComponent(back)}`);
    };
    // Another device on the home network: in this tab.
    if (!state.onThisComputer) return here();

    // The app's window: the server opens the member's browser, and the poll below sees the server
    // connected and moves on. A browser tab on this computer (the server alone, no app) has nobody
    // to open one, and a window opened after this wait would be blocked: in this tab then too.
    const result = await api("open", { target: "signin" }).catch(() => null);
    if (!result || !result.opened) return here();
    waitingForBrowser = true;
    render();
  }

  async function finish(body) {
    finishing = true;
    readError();
    render();
    const redo = again || noFolders();
    try {
      await api("finish", redo ? { ...body, again: true } : body);
      againRuns = redo;
    } catch (error) {
      finishing = false;
      text("library-error", error.message);
      $("library-error").hidden = false;
      render();
      return;
    }
    await refresh();
    finishing = false;
    render();
  }

  $("signin-form").addEventListener("submit", signIn);
  // A library was found or pointed at: show what comes along.
  function takeStash(stash) {
    state.stash = stash;
    moved = {};
    wrongPlace = {};
    mode = "stash";
    chosen = true;
  }

  // "Stash on this computer": what Stash left in its usual places, else the member says where.
  $("choose-stash").addEventListener("click", async () => {
    readError();
    const found = await api("stash", {}).catch(() => null);
    if (found && found.stash) {
      takeStash(found.stash);
      render();
      return;
    }
    openPicker("stash");
  });
  $("choose-address").addEventListener("click", () => {
    readError();
    mode = "address";
    render();
    $("address-url").focus();
  });
  async function askStash(event) {
    if (event) event.preventDefault();
    const address = $("address-url").value.trim();
    if (!address || asking) return;
    asking = true;
    readError();
    render();
    try {
      const found = await api("stash", { address, apiKey: needsKey ? $("address-key").value.trim() : "" });
      takeStash(found.stash);
    } catch (error) {
      const first = error.kind === "needsKey" && !needsKey;
      needsKey = needsKey || error.kind === "needsKey" || error.kind === "wrongKey";
      text("library-error", first ? "This Stash has a password, so it needs its API key." : error.message);
      $("library-error").hidden = false;
    }
    asking = false;
    render();
    if (mode === "address" && needsKey) $("address-key").focus();
  }
  $("address-step").addEventListener("submit", askStash);
  $("choose-server").addEventListener("click", () => openPicker("server"));
  $("choose-have").addEventListener("click", () => {
    readError();
    mode = "have";
    chosen = true;
    render();
  });
  $("choose-fresh").addEventListener("click", () => {
    readError();
    mode = "fresh";
    // Setting up again starts with the folders there are.
    if ((again || noFolders()) && !folders.length) folders = (libFolders || []).map((folder) => folder.path);
    render();
  });
  $("set-again").addEventListener("click", startAgain);
  $("connect-again").addEventListener("click", startAgain);
  $("working-stop").addEventListener("click", async () => {
    stopping = true;
    render();
    await api("stop", {}).catch(() => null);
    stopping = false;
    refresh();
  });
  $("start-fresh").addEventListener("click", () => { mode = "fresh"; render(); });
  $("back-to-stash").addEventListener("click", () => { mode = "stash"; render(); });
  $("use-stash").addEventListener("click", () => finish({ mode: "stash", moved, storage: storageChoice ? storageChoice.path : "", shareTags: $("share-tags").checked }));
  $("add-folder").addEventListener("click", () => openPicker("folder"));
  $("locate-stash").addEventListener("click", () => openPicker("stash"));
  $("browser-up").addEventListener("click", (event) => browse(event.currentTarget.dataset.parent || ""));
  $("browser-typed").addEventListener("submit", (event) => {
    event.preventDefault();
    const typed = $("browser-input").value.trim();
    if (typed) browse(typed);
  });
  $("browser-choose").addEventListener("click", () => choose());
  // The folder in `browsing` is the one: from the list's "Use this folder" or the system's dialog.
  async function choose() {
    if (!browsing) return;
    if (picking === "stash" || picking === "server") {
      try {
        const found = await api("stash", { path: browsing });
        takeStash(found.stash);
      } catch (error) {
        text("library-error", error.message);
        $("library-error").hidden = false;
        return;
      }
    } else if (picking === "settings") {
      try {
        await api("libfolders", { path: browsing, typed: true, photos: true });
      } catch (error) {
        text("set-error", error.message);
        $("set-error").hidden = false;
        return;
      }
      closePicker();
      loadLibFolders();
      refresh();
      return;
    } else if (picking === "storage") {
      try {
        storageChoice = await api("storage/check", { path: browsing });
      } catch (error) {
        text("library-error", error.message);
        $("library-error").hidden = false;
        return;
      }
    } else if (picking === "move") {
      $("set-error").hidden = true;
      try {
        await api("storage", { path: browsing });
      } catch (error) {
        text("set-error", error.message);
        $("set-error").hidden = false;
        return;
      }
      closePicker();
      refresh();
      return;
    } else if (picking === "moved") {
      const folder = pickingFor;
      moved[folder] = browsing;
      delete wrongPlace[folder];
      // Is it the one? A few of its videos are looked for there.
      api("stash/folder", { folder, path: browsing }).then((look) => {
        if (moved[folder] !== look.path) return;
        if (look.of && !look.found) wrongPlace[folder] = true;
        // The other folders of a NAS are beside it: they need no choosing of their own.
        Object.entries(look.beside || {}).forEach(([other, place]) => {
          if (moved[other] === undefined) moved[other] = place;
        });
        render();
      }).catch(() => null);
    } else if (!folders.includes(browsing)) {
      folders.push(browsing);
    }
    closePicker();
  }
  $("continue").addEventListener("click", () => {
    if (!folders.length) openPicker("folder");
    else finish({ mode: "fresh", folders, photos: $("with-photos").checked, storage: storageChoice ? storageChoice.path : "", shareTags: $("share-tags").checked });
  });
  $("open-library").addEventListener("click", () => openExternal("library"));
  $("open-settings").addEventListener("click", () => {
    $("browser").hidden = true; // a folder picker left open
    view = view === "settings" ? "home" : "settings";
    settingsPage = "";
    if (view === "settings") {
      loadScreen();
      loadLibFolders();
    }
    render();
  });
  $("nav-back").addEventListener("click", () => {
    if (!$("browser").hidden) {
      $(pickerError()).hidden = true;
      closePicker();
      return;
    }
    if (wantSignIn && state && !state.setupDone) {
      wantSignIn = false;
      waitingForBrowser = false;
    } else if (inSetup()) {
      readError();
      if (mode === "") leaveAgain();
      else {
        // One step back each: the address, the list of libraries, the first question.
        const remote = !!state.stash && state.stash.kind === "remote";
        mode = mode === "address" ? "have" : mode === "stash" && chosen ? (remote ? "address" : "have") : "";
        chosen = true;
      }
    } else if (view === "settings" && settingsPage) {
      if (settingsPage === "database") mdNote("");
      settingsPage = settingsPage === "database" ? "metadata" : "";
      $("set-error").hidden = true;
    } else {
      view = "home";
    }
    render();
  });
  $("other-signin-go").addEventListener("click", () => { wantSignIn = true; render(); });
  $("home-stop").addEventListener("click", async () => {
    stopping = true;
    render();
    await api("stop", {}).catch(() => null);
    stopping = false;
    refresh();
  });
  $("home-hashes-pause").addEventListener("click", () => {
    const paused = !!(state && state.home && state.home.fingerprintsPaused);
    saveSetting({ fingerprintsPaused: !paused });
  });
  $("scan-now").addEventListener("click", async () => {
    $("scan-now").disabled = true;
    await api("scan", {}).catch(() => null);
    refresh();
  });
  $("home-install").addEventListener("click", installUpdate);
  $("set-install").addEventListener("click", installUpdate);
  $("set-check").addEventListener("click", () => checkForUpdate(false));
  $("set-login").addEventListener("change", (event) => saveSetting({ startAtLogin: event.target.checked }, event.target));
  $("set-scan").addEventListener("change", (event) => saveSetting({ autoScan: event.target.checked }, event.target));
  $("set-covers").addEventListener("change", (event) => saveSetting({ autoCovers: event.target.checked }, event.target));
  $("set-lowres").addEventListener("change", (event) => saveSetting({ lowRes: event.target.checked }, event.target));
  $("set-tv").addEventListener("change", (event) => saveSetting({ tv: event.target.checked }, event.target));
  $("set-tv-stream").addEventListener("change", (event) => saveSetting({ tvStream: event.target.checked }, event.target));
  $("set-tv-channel").addEventListener("change", (event) => saveSetting({ tvStreamChannel: event.target.value }));
  // The stream's address and the playlist for TV apps, each with its Copy.
  for (const [field, button] of [["set-tv-stream-url", "set-tv-stream-copy"], ["set-tv-playlist-url", "set-tv-playlist-copy"]]) {
    $(button).addEventListener("click", async () => {
      const url = $(field).value;
      try {
        await navigator.clipboard.writeText(url);
      } catch (_) {
        $(field).select();
        document.execCommand("copy");
      }
      text(button, "Copied");
      setTimeout(() => text(button, "Copy"), 2000);
    });
  }
  $("set-hashes").addEventListener("change", (event) => saveSetting({ shareTags: event.target.checked }, event.target));
  $("set-hashes-info").addEventListener("click", (event) => {
    const open = $("set-hashes-more").hidden;
    $("set-hashes-more").hidden = !open;
    event.currentTarget.setAttribute("aria-expanded", String(open));
  });
  document.querySelectorAll(".set-menu__item").forEach((item) => item.addEventListener("click", () => {
    settingsPage = item.dataset.page;
    $("set-error").hidden = true;
    if (settingsPage === "metadata") loadMetadata();
    if (settingsPage === "library") loadLibFolders();
    if (settingsPage === "screen") loadScreen();
    render();
    window.scrollTo(0, 0);
  }));
  $("md-form").addEventListener("submit", (event) => {
    event.preventDefault();
    const offer = ((metadata && metadata.known) || []).find((known) => known.id === mdAdding);
    const endpoint = offer ? offer.endpoint : $("md-endpoint").value.trim();
    const apiKey = $("md-key").value.trim();
    if (!endpoint || !apiKey) return;
    metadataPost("add", "metadata/sources", { endpoint, apiKey }, () => {
      mdAdding = "";
      if (settingsPage === "database") settingsPage = "metadata";
      render();
      mdNote("Added. Your videos are being looked up now.");
    });
  });
  $("md-automatic").addEventListener("change", (event) => metadataPost("switch", "metadata/settings", { automatic: event.target.checked }));
  $("md-filenames").addEventListener("change", (event) => metadataPost("switch", "metadata/settings", { fileNames: event.target.checked }));
  $("md-lookup").addEventListener("click", () => metadataPost("lookup", "metadata/lookup", { again: true }, (answer) => {
    mdNote(answer && answer.started ? "Looking your videos up." : "Already looking them up.");
    loadMetadata();
  }));
  $("manage").addEventListener("click", () => openExternal("manage"));
  $("scr-wallpaper").addEventListener("change", (event) => saveScreen({ wallpaper: event.target.checked }));
  $("scr-per-screen").addEventListener("change", (event) => saveScreen({ perScreen: event.target.checked }));
  $("scr-wallpaper-every").addEventListener("change", (event) => saveScreen({ wallpaperEveryMinutes: Number(event.target.value) }));
  $("scr-next").addEventListener("click", async () => {
    screenBusy = true;
    renderScreen();
    try { screenState = await api("screen/next", {}); } catch (error) { /* no photo right now */ }
    screenBusy = false;
    render();
  });
  $("scr-saver").addEventListener("change", (event) => saveScreen({ saver: event.target.checked }));
  $("scr-saver-open").addEventListener("click", () => api("screen/saver/settings", {}).catch(() => null));
  $("scr-saver-every").addEventListener("change", (event) => saveScreen({ saverEverySeconds: Number(event.target.value) }));
  $("scr-saver-idle").addEventListener("change", (event) => saveScreen({ saverIdleMinutes: Number(event.target.value) }));
  $("scr-source").addEventListener("change", (event) => saveScreen({ source: event.target.value, photos: { orientation: "landscape", quality: "1080" } }));
  $("set-add-folder").addEventListener("click", () => openPicker("settings"));
  $("storage-change").addEventListener("click", () => openPicker("storage"));
  // Another browser than the one the app opens: the same sign-in link, to copy. Nothing is opened.
  $("signin-other").addEventListener("click", async () => {
    $("connect-error").hidden = true;
    const result = await api("open", { target: "signin", copy: true }).catch((error) => {
      text("connect-error", error.message);
      $("connect-error").hidden = false;
      return null;
    });
    if (!result || !result.url) return;
    $("signin-url").value = result.url;
    $("signin-copy").hidden = false;
    $("signin-other").hidden = true;
    $("signin-url").select();
  });
  $("signin-copy-go").addEventListener("click", async () => {
    const url = $("signin-url").value;
    try {
      await navigator.clipboard.writeText(url);
    } catch (_) {
      $("signin-url").select();
      document.execCommand("copy");
    }
    text("signin-copy-go", "Copied");
    setTimeout(() => text("signin-copy-go", "Copy"), 2000);
    waitingForBrowser = true;
    render();
  });
  $("share-info").addEventListener("click", (event) => {
    const open = $("share-note").hidden;
    $("share-note").hidden = !open;
    event.currentTarget.setAttribute("aria-expanded", String(open));
  });
  $("set-storage").addEventListener("click", () => openPicker("move"));
  $("set-use-other").addEventListener("click", (event) => {
    const id = event.currentTarget.dataset.id;
    confirmOnce(`other:${id}`, async () => {
      try {
        await api("library", { libraryOf: id });
      } catch (error) {
        text("set-error", error.message);
        $("set-error").hidden = false;
      }
      loadLibFolders();
      refresh();
    });
  });
  $("set-disconnect").addEventListener("click", () => confirmOnce("disconnect", async () => {
    $("set-disconnect").disabled = true;
    try {
      await api("disconnect", {});
      view = "home";
    } catch (error) {
      text("set-error", error.message);
      $("set-error").hidden = false;
    }
    $("set-disconnect").disabled = false;
    refresh();
  }));

  // ---- polling -----------------------------------------------------------

  async function refresh() {
    try {
      state = await api(again || noFolders() ? "state?again=1" : "state");
    } catch (error) {
      state = state || null;
    }
    // While the settings are open, the other computers and the screen are looked at again now and
    // then: goonsesh names the member's other computers a moment after the settings opened.
    if (view === "settings" && Date.now() - screenLoadedAt > 10000) loadScreen();
    // An answer this screen cannot draw must not leave it on its loading circle for good, with
    // nothing to press (2026-12-01): it says so, and the next poll tries again.
    try {
      render();
      $("load-error").hidden = true;
    } catch (error) {
      console.error(error);
      show("loading");
      $("load-error").hidden = false;
    }
  }

  refresh();
  setInterval(() => { if (!finishing) refresh(); }, POLL_MS);
})();
