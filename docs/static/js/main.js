(function () {
  "use strict";

  const THEME_KEY = "oscar-im-theme";

  function getStoredTheme() {
    try {
      return localStorage.getItem(THEME_KEY);
    } catch (_) {
      return null;
    }
  }

  function preferredTheme() {
    const stored = getStoredTheme();
    if (stored === "light" || stored === "dark") {
      return stored;
    }
    return window.matchMedia && window.matchMedia("(prefers-color-scheme: dark)").matches
      ? "dark"
      : "light";
  }

  function applyTheme(theme, emit) {
    document.documentElement.setAttribute("data-theme", theme);
    if (emit) {
      document.dispatchEvent(new CustomEvent("theme-change", { detail: { theme } }));
    }
  }

  // Theme toggle
  const themeBtn = document.getElementById("theme-toggle");
  if (themeBtn) {
    themeBtn.addEventListener("click", function () {
      const current = document.documentElement.getAttribute("data-theme") || preferredTheme();
      const next = current === "dark" ? "light" : "dark";
      try {
        localStorage.setItem(THEME_KEY, next);
      } catch (_) {
        // Ignore storage errors (private browsing)
      }
      applyTheme(next, true);
    });
  }

  // Mobile sidebar drawer
  const menuToggle = document.getElementById("menu-toggle");
  const backdrop = document.getElementById("sidebar-backdrop");
  function setSidebarOpen(open) {
    document.body.classList.toggle("sidebar-open", open);
    if (menuToggle) {
      menuToggle.setAttribute("aria-expanded", String(open));
    }
  }
  if (menuToggle) {
    menuToggle.addEventListener("click", function () {
      setSidebarOpen(!document.body.classList.contains("sidebar-open"));
    });
  }
  if (backdrop) {
    backdrop.addEventListener("click", function () {
      setSidebarOpen(false);
    });
  }

  // Wrap tables for horizontal scrolling
  document.querySelectorAll(".doc-content table").forEach(function (table) {
    if (table.parentElement && table.parentElement.classList.contains("table-wrap")) {
      return;
    }
    const wrap = document.createElement("div");
    wrap.className = "table-wrap";
    table.parentNode.insertBefore(wrap, table);
    wrap.appendChild(table);
  });

  // Copy-to-clipboard buttons on code blocks
  document.querySelectorAll("pre > code").forEach(function (codeEl) {
    const pre = codeEl.parentElement;
    if (!pre || pre.classList.contains("mermaid")) {
      return;
    }
    const btn = document.createElement("button");
    btn.type = "button";
    btn.className = "copy-btn";
    btn.textContent = "Copy";
    btn.setAttribute("aria-label", "Copy code to clipboard");
    btn.addEventListener("click", async function () {
      const text = codeEl.textContent || "";
      try {
        if (navigator.clipboard && window.isSecureContext) {
          await navigator.clipboard.writeText(text);
        } else {
          const ta = document.createElement("textarea");
          ta.value = text;
          ta.style.position = "fixed";
          ta.style.opacity = "0";
          document.body.appendChild(ta);
          ta.select();
          document.execCommand("copy");
          document.body.removeChild(ta);
        }
        btn.textContent = "Copied";
        btn.classList.add("is-copied");
        setTimeout(function () {
          btn.textContent = "Copy";
          btn.classList.remove("is-copied");
        }, 1600);
      } catch (_) {
        btn.textContent = "Failed";
        setTimeout(function () {
          btn.textContent = "Copy";
        }, 1600);
      }
    });
    pre.appendChild(btn);
  });

  // TOC scrollspy
  const tocLinks = Array.from(document.querySelectorAll(".toc-nav a[href^='#']"));
  if (tocLinks.length > 0 && "IntersectionObserver" in window) {
    const targets = tocLinks
      .map(function (link) {
        const id = decodeURIComponent(link.getAttribute("href").slice(1));
        const el = document.getElementById(id);
        return el ? { link, el } : null;
      })
      .filter(Boolean);

    function setActive(id) {
      tocLinks.forEach(function (link) {
        const href = decodeURIComponent(link.getAttribute("href").slice(1));
        link.classList.toggle("is-active", href === id);
      });
    }

    const observer = new IntersectionObserver(
      function (entries) {
        const visible = entries
          .filter(function (entry) {
            return entry.isIntersecting;
          })
          .sort(function (a, b) {
            return a.boundingClientRect.top - b.boundingClientRect.top;
          });
        if (visible.length > 0) {
          setActive(visible[0].target.id);
        }
      },
      { rootMargin: "-72px 0px -70% 0px", threshold: 0.1 }
    );

    targets.forEach(function (t) {
      observer.observe(t.el);
    });
  }

  // Client-side instant search modal
  const searchModal = document.getElementById("search-modal");
  const searchTrigger = document.getElementById("search-trigger");
  const searchInput = document.getElementById("search-input");
  const searchResults = document.getElementById("search-results");
  const searchIndexURL = document.body.getAttribute("data-search-index") || "/index.json";

  let indexPromise = null;
  let selectedIdx = -1;
  let lastItems = [];

  function escapeHTML(str) {
    return String(str)
      .replace(/&/g, "&amp;")
      .replace(/</g, "&lt;")
      .replace(/>/g, "&gt;")
      .replace(/"/g, "&quot;");
  }

  function highlight(text, terms) {
    let out = escapeHTML(text);
    terms.forEach(function (term) {
      if (!term) return;
      const escaped = term.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
      const re = new RegExp("(" + escaped + ")", "gi");
      out = out.replace(re, "<mark>$1</mark>");
    });
    return out;
  }

  function loadIndex() {
    if (!indexPromise) {
      indexPromise = fetch(searchIndexURL)
        .then(function (res) {
          if (!res.ok) throw new Error("Failed to load search index");
          return res.json();
        })
        .catch(function () {
          return [];
        });
    }
    return indexPromise;
  }

  function snippetFor(item, terms) {
    const body = item.content || item.description || "";
    const lower = body.toLowerCase();
    let idx = -1;
    for (let i = 0; i < terms.length; i++) {
      const pos = lower.indexOf(terms[i]);
      if (pos !== -1 && (idx === -1 || pos < idx)) {
        idx = pos;
      }
    }
    if (idx === -1) {
      return (item.description || body).slice(0, 140);
    }
    const start = Math.max(0, idx - 48);
    const end = Math.min(body.length, idx + 110);
    return (start > 0 ? "…" : "") + body.slice(start, end) + (end < body.length ? "…" : "");
  }

  function renderResults(query, docs) {
    const clean = query.trim().toLowerCase();
    if (!clean) {
      searchResults.innerHTML = '<div class="search-empty">Type to search documentation pages, flags, and concepts.</div>';
      lastItems = [];
      selectedIdx = -1;
      return;
    }

    const terms = clean.split(/\s+/).filter(Boolean);
    const scored = [];
    docs.forEach(function (doc) {
      const title = (doc.title || "").toLowerCase();
      const desc = (doc.description || "").toLowerCase();
      const section = (doc.section || "").toLowerCase();
      const content = (doc.content || "").toLowerCase();
      let score = 0;
      let matchedAll = true;
      for (let i = 0; i < terms.length; i++) {
        const t = terms[i];
        const inTitle = title.includes(t);
        const inDesc = desc.includes(t);
        const inSection = section.includes(t);
        const inContent = content.includes(t);
        if (!inTitle && !inDesc && !inSection && !inContent) {
          matchedAll = false;
          break;
        }
        if (inTitle) score += 12;
        if (inDesc) score += 5;
        if (inSection) score += 3;
        if (inContent) score += 1;
      }
      if (matchedAll) {
        scored.push({ doc, score });
      }
    });

    scored.sort(function (a, b) {
      return b.score - a.score;
    });

    const top = scored.slice(0, 12);
    lastItems = top.map(function (entry) {
      return entry.doc;
    });
    selectedIdx = top.length > 0 ? 0 : -1;

    if (top.length === 0) {
      searchResults.innerHTML =
        '<div class="search-empty">No results for <strong>' + escapeHTML(query) + "</strong>.</div>";
      return;
    }

    searchResults.innerHTML = top
      .map(function (entry, i) {
        const d = entry.doc;
        const cls = i === 0 ? "search-item is-selected" : "search-item";
        return (
          '<a class="' +
          cls +
          '" href="' +
          escapeHTML(d.permalink) +
          '" data-idx="' +
          i +
          '">' +
          '<div class="search-item-meta">' +
          escapeHTML(d.section || "Docs") +
          "</div>" +
          '<div class="search-item-title">' +
          highlight(d.title || "Untitled", terms) +
          "</div>" +
          '<div class="search-item-snippet">' +
          highlight(snippetFor(d, terms), terms) +
          "</div>" +
          "</a>"
        );
      })
      .join("");
  }

  function updateSelection() {
    searchResults.querySelectorAll(".search-item").forEach(function (el, i) {
      el.classList.toggle("is-selected", i === selectedIdx);
      if (i === selectedIdx) {
        el.scrollIntoView({ block: "nearest" });
      }
    });
  }

  function openSearch() {
    if (!searchModal || !searchInput) return;
    searchModal.classList.add("is-open");
    searchModal.setAttribute("aria-hidden", "false");
    searchInput.focus();
    loadIndex().then(function (docs) {
      renderResults(searchInput.value, docs);
    });
  }

  function closeSearch() {
    if (!searchModal) return;
    searchModal.classList.remove("is-open");
    searchModal.setAttribute("aria-hidden", "true");
  }

  if (searchTrigger) {
    searchTrigger.addEventListener("click", openSearch);
  }

  if (searchModal) {
    searchModal.addEventListener("click", function (ev) {
      if (ev.target === searchModal) {
        closeSearch();
      }
    });
  }

  if (searchInput) {
    searchInput.addEventListener("input", function () {
      loadIndex().then(function (docs) {
        renderResults(searchInput.value, docs);
      });
    });

    searchInput.addEventListener("keydown", function (ev) {
      if (ev.key === "ArrowDown" && lastItems.length > 0) {
        ev.preventDefault();
        selectedIdx = (selectedIdx + 1) % lastItems.length;
        updateSelection();
      } else if (ev.key === "ArrowUp" && lastItems.length > 0) {
        ev.preventDefault();
        selectedIdx = (selectedIdx - 1 + lastItems.length) % lastItems.length;
        updateSelection();
      } else if (ev.key === "Enter" && selectedIdx >= 0 && lastItems[selectedIdx]) {
        ev.preventDefault();
        window.location.href = lastItems[selectedIdx].permalink;
      } else if (ev.key === "Escape") {
        closeSearch();
      }
    });
  }

  document.addEventListener("keydown", function (ev) {
    const tag = (ev.target && ev.target.tagName) || "";
    const inField = tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT" || (ev.target && ev.target.isContentEditable);

    if ((ev.ctrlKey || ev.metaKey) && ev.key.toLowerCase() === "k") {
      ev.preventDefault();
      if (searchModal && searchModal.classList.contains("is-open")) {
        closeSearch();
      } else {
        openSearch();
      }
    } else if (ev.key === "/" && !inField && searchModal && !searchModal.classList.contains("is-open")) {
      ev.preventDefault();
      openSearch();
    } else if (ev.key === "Escape") {
      if (searchModal && searchModal.classList.contains("is-open")) {
        closeSearch();
      }
      if (document.body.classList.contains("sidebar-open")) {
        setSidebarOpen(false);
      }
    }
  });
})();
