// The Catalog and Configure pages of the dashboard. This script is part of
// rlock and runs in the page, with what the page gives it.
rlock.extend("catalog", (page) => {
  const { h, said, render, button, summary, bytes, section, count, skeleton } = page;
  const ui = { catalogQ: "", catalogError: "", catalogAdded: false, catalogHost: "", approveError: "", tokenError: "", tokenSaved: false };
  const listed = page.watch("entries", ["catalog"]);
  const providers = page.watch("providers", ["catalog", "configure"]);
  const settings = page.watch("config", ["configure"]);
  // Downloads move on without any run ending, so the catalog is asked again.
  page.every(15000, () => page.view() === "catalog" && listed.refresh());

  const STYLE = `
    .catalog-places summary {
      cursor: pointer;
    }
    .catalog-place {
      display: flex;
      flex-wrap: wrap;
      align-items: center;
      gap: 0.5rem;
    }
    .catalog-place.failed {
      color: var(--bad, inherit);
    }
    .catalog-progress {
      width: 8rem;
      height: 0.5rem;
      accent-color: var(--weld);
    }
    .tag-row {
      display: flex;
      flex-wrap: wrap;
      gap: 0.25rem;
    }
    .catalog-add {
      display: flex;
      flex-wrap: wrap;
      align-items: center;
      gap: 0.5rem;
      margin-top: 0.625rem;
    }
    .catalog-add input,
    .catalog-add select {
      height: 2rem;
      padding: 0 0.625rem;
      border: 1px solid var(--edge);
      border-radius: 4px;
      background: var(--sheet);
      color: var(--ink);
      font: inherit;
    }
    .catalog-add input[name="name"],
    .catalog-add input[name="about"],
    .catalog-add input[name="licence"] {
      width: 14rem;
    }
    .catalog-add input[name="ref"] {
      flex: 1 1 20rem;
      min-width: 12rem;
    }
    .catalog-add input[type="password"] {
      width: 18rem;
    }
    .catalog-say {
      margin-top: 0.5rem;
      color: var(--muted);
    }
    .catalog-say.good {
      color: var(--good);
    }
    .catalog-say.bad {
      color: var(--bad);
    }
  `;

  const PLACES = {
    ready: "ready",
    downloading: "downloading",
    unpacking: "unpacking",
    queued: "queued",
    approval: "needs approval",
    failed: "failed",
    partial: "partial",
    another: "something else has this name",
  };
  const placeWords = (p) => (PLACES[p.state] || p.state) + (p.percent >= 0 ? ` ${p.percent}%` : "");
  const progress = (p) =>
    p.percent >= 0 && h("progress", { class: "catalog-progress", max: "100", value: p.percent, "aria-label": `${p.percent}% downloaded` });

  async function approve(name, host) {
    ui.approveError = "";
    try {
      await page.post("approve", { name, host });
      listed.refresh();
    } catch (err) {
      ui.approveError = said(err) || "Could not approve it.";
      render();
    }
  }

  function placeLine(name, p) {
    return h(
      "div",
      { class: "catalog-place " + p.state, key: p.host },
      h("span", null, `${p.host}: ${placeWords(p)}`),
      progress(p),
      p.detail && p.state !== "approval" && h("span", { class: "muted" }, p.detail),
      p.state === "approval" && button("Approve", () => approve(name, p.host)),
    );
  }

  // One line however many hosts there are; the list behind it says which.
  function catalogStatus(e) {
    const places = e.places || [];
    if (ui.catalogHost) {
      const p = places.find((p) => p.host === ui.catalogHost);
      return p ? placeLine(e.name, p) : h("span", { class: "muted" }, "not on this host");
    }
    if (!places.length) return h("span", { class: "muted" }, e.summary || "not synced");
    const running = places.filter((p) => p.state === "downloading");
    return h(
      "details",
      { class: "catalog-places" },
      summary(e.summary),
      places.map((p) => placeLine(e.name, p)),
      running.length === 1 && progress(running[0]),
    );
  }

  function catalogRow(e) {
    return h(
      "tr",
      { key: e.name },
      h("td", { class: "dataset" }, h("b", null, e.name)),
      h("td", null, e.kind || "–"),
      h("td", null, e.provider || "–"),
      h("td", null, e.licence || "–"),
      h("td", { class: "num" }, bytes(e.size)),
      h("td", { class: "clip" }, h("p", { class: "brief" }, e.description || "")),
      h("td", null, catalogStatus(e)),
    );
  }

  function catalogAddForm(providers) {
    return h(
      "form",
      { class: "catalog-add", onsubmit: addCatalogEntry },
      h("select", { name: "provider", "aria-label": "Provider" }, h("option", { value: "" }, "Any provider"), providers.map((p) => h("option", { value: p, key: p }, p))),
      h("input", { name: "ref", placeholder: "Reference or URL", required: "", autocomplete: "off", "aria-label": "Reference" }),
      h("input", { name: "name", placeholder: "Name, if not that of the source", autocomplete: "off", "aria-label": "Name" }),
      h("input", { name: "about", placeholder: "What it is, if the source does not say", autocomplete: "off", "aria-label": "Description" }),
      h("input", { name: "licence", placeholder: "Licence, if the source does not say", autocomplete: "off", "aria-label": "Licence" }),
      h("button", { type: "submit", class: "button fresh" }, "Add"),
    );
  }

  async function addCatalogEntry(event) {
    event.preventDefault();
    const form = event.target;
    ui.catalogError = "";
    ui.catalogAdded = false;
    try {
      await page.post("entries", Object.fromEntries(new FormData(form)));
      form.reset();
      ui.catalogAdded = true;
      listed.refresh();
    } catch (err) {
      ui.catalogError = said(err) || "Could not add the entry.";
      render();
    }
  }

  function catalogView() {
    const page = (...kids) => h("main", { class: "wrap", id: "main", tabindex: -1 }, h("h1", null, "Catalog"), ...kids);
    const report = listed.data();
    const known = providers.data() || [];
    if (!report)
      return page(
        listed.error()
          ? h("p", { class: "notice" }, "The catalog could not be read. " + listed.error())
          : skeleton(4),
      );
    const query = (ui.catalogQ || "").trim().toLowerCase();
    const all = report.entries || [];
    const hostNames = [...new Set((report.hosts || []).map((host) => host.host))];
    if (ui.catalogHost && !hostNames.includes(ui.catalogHost)) ui.catalogHost = "";
    const entries = all
      .filter(
        (e) =>
          !query ||
          [e.name, e.kind, e.provider, e.licence, e.description, e.summary].some((v) => (v || "").toLowerCase().includes(query)),
      )
      .sort((a, b) => a.name.localeCompare(b.name));
    const down = (report.hosts || []).filter((host) => host.error).map((host) => host.host);
    return page(
      report.error && h("p", { class: "notice" }, "The catalog could not be read. " + report.error),
      report.readError && h("p", { class: "notice" }, "Some entries could not be read. " + report.readError),
      report.availabilityError && !down.length && h("p", { class: "say" }, "Could not check which hosts have each dataset. " + report.availabilityError),
      section(
        "Add an entry",
        "Give a HuggingFace org/name or the address of a file. The library needs a licence, so fill it in when the source does not state one.",
        catalogAddForm(known),
        ui.catalogAdded && h("p", { class: "catalog-say good" }, "Added to the catalog."),
        ui.catalogError && h("p", { class: "catalog-say bad" }, ui.catalogError),
      ),
      section(
        "What is in the catalog?",
        all.length ? `${count(all.length, "entry", "entries")}. Pick a host to see only how things are there.` : "Nothing yet.",
        ui.approveError && h("p", { class: "catalog-say bad" }, ui.approveError),
        down.length > 0 && h("p", { class: "say" }, `Could not reach ${down.join(" and ")}, so those hosts are not shown.`),
        h(
          "div",
          { class: "filters" },
          h(
            "label",
            null,
            h("span", null, "Search"),
            h("input", {
              type: "search",
              value: ui.catalogQ,
              placeholder: "Name, kind, licence, description or state",
              autocomplete: "off",
              spellcheck: "false",
              oninput: (e) => {
                ui.catalogQ = e.target.value;
                clearTimeout(ui.catalogTyping);
                ui.catalogTyping = setTimeout(render, 120);
              },
            }),
          ),
          hostNames.length > 1 &&
            h(
              "label",
              null,
              h("span", null, "Host"),
              h(
                "select",
                {
                  value: ui.catalogHost || "",
                  onchange: (e) => {
                    ui.catalogHost = e.target.value;
                    render();
                  },
                },
                h("option", { value: "" }, "All hosts"),
                hostNames.map((host) => h("option", { value: host, key: host }, host)),
              ),
            ),
        ),
        entries.length
          ? h(
              "table",
              { style: "margin-top: 0.5rem", "aria-label": "Catalog" },
              h(
                "thead",
                null,
                h(
                  "tr",
                  null,
                  h("th", { scope: "col" }, "Name"),
                  h("th", { scope: "col" }, "Kind"),
                  h("th", { scope: "col" }, "Provider"),
                  h("th", { scope: "col" }, "Licence"),
                  h("th", { scope: "col", class: "num" }, "Size"),
                  h("th", { scope: "col" }, "Description"),
                  h("th", { scope: "col" }, "Status"),
                ),
              ),
              h("tbody", null, entries.map(catalogRow)),
            )
          : h("p", { class: "nothing" }, h("b", null, query ? "No entries match" : "The catalog is empty"), query ? "Try another search." : "Use the form above to add the first entry."),
      ),
    );
  }

  function tokenForm(config) {
    return h(
      "form",
      { class: "catalog-add", onsubmit: setTokenForm },
      h("input", {
        type: "password",
        name: "token",
        placeholder: config.tokenSet ? "New token" : "HuggingFace token",
        autocomplete: "off",
        "aria-label": "HuggingFace token",
      }),
      h("button", { type: "submit", class: "button fresh" }, config.tokenSet ? "Replace" : "Set"),
      config.tokenSet && config.tokenSource !== "env" && h("button", { type: "button", class: "button", onclick: clearToken }, "Clear"),
    );
  }

  async function saveToken(body) {
    ui.tokenError = "";
    ui.tokenSaved = false;
    try {
      await page.post("token", body);
      ui.tokenSaved = true;
      settings.refresh();
    } catch (err) {
      ui.tokenError = said(err) || "Could not set the token.";
      render();
    }
  }
  function setTokenForm(event) {
    event.preventDefault();
    saveToken({ provider: "huggingface", token: new FormData(event.target).get("token") || "" });
  }
  const clearToken = () => saveToken({ provider: "huggingface", token: "" });

  function configureView() {
    const page = (...kids) => h("main", { class: "wrap", id: "main", tabindex: -1 }, h("h1", null, "Configure"), ...kids);
    const config = settings.data();
    if (!config)
      return page(
        settings.error()
          ? h("p", { class: "notice" }, "The configuration could not be read. " + settings.error())
          : skeleton(3),
      );
    return page(
      section(
        "Providers",
        "These can resolve a reference into a catalog entry.",
        config.providers.length
          ? h("div", { class: "tag-row" }, config.providers.map((p) => h("span", { class: "tag", key: p }, p)))
          : h("p", { class: "nothing" }, "No providers are registered."),
      ),
      section(
        "Hosts",
        "SSH aliases from remote.json. The catalog shows which hosts have each dataset.",
        config.hosts.length
          ? h("div", { class: "tag-row" }, config.hosts.map((host) => h("span", { class: "tag", key: host }, host)))
          : h("p", { class: "nothing" }, "No remote hosts are configured."),
      ),
      section(
        "HuggingFace token",
        "Used by the huggingface provider. Only whether one is set is shown, never its value.",
        h(
          "p",
          { class: "say" },
          config.tokenSet
            ? config.tokenSource === "env"
              ? "A token is set from the environment."
              : "A token is set."
            : "No token is set.",
        ),
        tokenForm(config),
        ui.tokenSaved && h("p", { class: "catalog-say good" }, "Saved."),
        ui.tokenError && h("p", { class: "catalog-say bad" }, ui.tokenError),
      ),
    );
  }

  return { views: { catalog: catalogView, configure: configureView }, style: STYLE };
});
