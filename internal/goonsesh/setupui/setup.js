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
  let mode = "";            // "" until chosen | "stash" | "fresh"
  let folders = [];         // chosen folders (fresh mode)
  let browsing = "";        // folder picker: current path
  let picking = "folder";   // what the picker is for: "folder" | "stash" | "moved"
  let pickingFor = "";      // "moved": the Stash folder a place is being chosen for
  let moved = {};           // Stash folder → where it is on this computer ("" = left out)
  let finishing = false;
  let waitingForBrowser = false;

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
    if (!response.ok) throw new Error(data.message || data.error || `HTTP ${response.status}`);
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

    if (!state.connected) {
      $("connect-text").hidden = waitingForBrowser;
      $("connect-waiting").hidden = !waitingForBrowser;
      $("signin").textContent = waitingForBrowser ? "Open it again" : "Sign in with goonsesh";
      $("signin").disabled = !state.connectURL;
      const failing = !!state.agentError && !state.connectURL;
      if (failing) {
        $("connect-error").hidden = false;
        $("connect-error").textContent = AGENT_ERRORS[state.agentErrorKind] || AGENT_ERRORS.unavailable;
      }
      return show("connect");
    }

    if (!state.setupDone || finishing) {
      if (state.job || finishing) return renderWorking();
      return renderLibrary();
    }

    if (state.job) return renderWorking();
    return renderDone();
  }

  function renderLibrary() {
    text("signed-in", state.ownerName ? `✓ Signed in as @${state.ownerName}` : "✓ Signed in");
    const stash = state.stash;
    // A Stash that was found is offered at once. Without one the member is asked first: the way to
    // bring a library over was a small link under the folder list, and nobody saw it.
    if (!mode && stash) mode = "stash";
    const locating = !$("browser").hidden;

    $("library-choice").hidden = mode !== "" || locating;
    $("choice-actions").hidden = mode !== "" || locating;
    $("stash-offer").hidden = mode !== "stash";
    $("stash-actions").hidden = mode !== "stash";
    $("folders-step").hidden = mode !== "fresh";
    $("folder-actions").hidden = mode !== "fresh";
    $("back-to-stash").hidden = !stash;
    $("locate-stash").hidden = locating || mode === "";
    $("locate-stash").textContent = stash ? "My Stash library is somewhere else" : "I use Stash: bring that library over instead";

    if (stash) {
      const parts = [stash.location];
      if (stash.scenes >= 0) parts.push(plural(stash.scenes, "scene", "scenes"));
      parts.push(plural(stash.folders.length, "folder", "folders"));
      text("stash-meta", parts.join(" · "));
      renderMoved(stash);
    }
    renderFolders();
    show("library");
  }

  // A Stash folder that is not on this computer under its name (Stash in a container, a drive that
  // is called something else here): the member says where it is, or leaves it out.
  function renderMoved(stash) {
    const missing = stash.folders.filter((folder) => folder.missing);
    $("stash-moved").hidden = missing.length === 0;
    $("stash-missing").replaceChildren(...missing.map((folder) => {
      const li = document.createElement("li");
      const span = document.createElement("span");
      span.textContent = folder.path;
      const now = document.createElement("small");
      const place = moved[folder.path];
      now.textContent = place === undefined ? "Not found on this computer" : place === "" ? "Left out" : `Here: ${place}`;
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
    const kept = stash.folders.filter((folder) => !folder.missing || moved[folder.path]).length;
    $("use-stash").disabled = missing.some((folder) => moved[folder.path] === undefined) || kept === 0;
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
        renderFolders();
      });
      li.append(span, remove);
      return li;
    }));
    $("continue").disabled = folders.length === 0;
  }

  function renderWorking() {
    const job = state.job;
    text("job-text", job ? job.description : "Getting things ready…");
    const hasProgress = job && job.progress >= 0;
    $("job-bar").style.width = hasProgress ? `${Math.round(job.progress * 100)}%` : "8%";
    show("working");
  }

  function renderDone() {
    text("done-text", state.sceneCount > 0
      ? `${plural(state.sceneCount, "scene is", "scenes are")} in your library.`
      : "Your library is set up. New videos show up after the next scan.");
    $("premium-note").hidden = !!state.remoteAccess;
    $("tray-note").hidden = !state.inApp;
    $("tray-note").textContent = `Goonsesh Server keeps running in your ${state.trayPlace || "menu bar"}. You can close this window.`;
    show("done");
  }

  // ---- folder picker -----------------------------------------------------

  const PICKER_PURPOSE = {
    folder: "",
    stash: "Choose the folder that holds Stash's config.yml. Where that is:",
    moved: "",
  };

  function openPicker(purpose, forFolder) {
    picking = purpose;
    pickingFor = forFolder || "";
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
    render();
  }

  async function browse(path) {
    try {
      const data = await api(`folders?path=${encodeURIComponent(path || "")}`);
      $("library-error").hidden = true;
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
      if (!data.folders.length) {
        const empty = document.createElement("li");
        empty.className = "picker__empty";
        empty.textContent = "No folders in here.";
        list.replaceChildren(empty);
        return;
      }
      list.replaceChildren(...data.folders.map((folder) => {
        const li = document.createElement("li");
        const button = document.createElement("button");
        button.type = "button";
        button.textContent = folder.name;
        button.addEventListener("click", () => browse(folder.path));
        li.append(button);
        return li;
      }));
    } catch (error) {
      text("library-error", `Couldn't open that folder: ${error.message}`);
      $("library-error").hidden = false;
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
    $("library-error").hidden = true;
    render();
    try {
      await api("finish", body);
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
  $("choose-stash").addEventListener("click", () => openPicker("stash"));
  $("choose-fresh").addEventListener("click", () => { mode = "fresh"; render(); });
  $("start-fresh").addEventListener("click", () => { mode = "fresh"; render(); });
  $("back-to-stash").addEventListener("click", () => { mode = "stash"; render(); });
  $("use-stash").addEventListener("click", () => finish({ mode: "stash", moved }));
  $("add-folder").addEventListener("click", () => openPicker("folder"));
  $("locate-stash").addEventListener("click", () => openPicker("stash"));
  $("browser-up").addEventListener("click", (event) => browse(event.currentTarget.dataset.parent || ""));
  $("browser-typed").addEventListener("submit", (event) => {
    event.preventDefault();
    const typed = $("browser-input").value.trim();
    if (typed) browse(typed);
  });
  $("browser-cancel").addEventListener("click", closePicker);
  $("browser-choose").addEventListener("click", async () => {
    if (!browsing) return;
    if (picking === "stash") {
      try {
        const found = await api("stash", { path: browsing });
        state.stash = found.stash;
        moved = {};
        mode = "stash";
      } catch (error) {
        text("library-error", error.message);
        $("library-error").hidden = false;
        return;
      }
    } else if (picking === "moved") {
      moved[pickingFor] = browsing;
    } else if (!folders.includes(browsing)) {
      folders.push(browsing);
    }
    closePicker();
  });
  $("continue").addEventListener("click", () => finish({ mode: "fresh", folders, photos: $("with-photos").checked }));
  $("open-library").addEventListener("click", () => openExternal("library"));
  $("manage").addEventListener("click", () => openExternal("manage"));

  // ---- polling -----------------------------------------------------------

  async function refresh() {
    try {
      state = await api("state");
    } catch (error) {
      state = state || null;
    }
    render();
  }

  refresh();
  setInterval(() => { if (!finishing) refresh(); }, POLL_MS);
})();
