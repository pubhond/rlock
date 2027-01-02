// What rlock gives the page of an extension in its frame. The frame can reach
// nothing by itself: every request goes as a message to the dashboard around
// it, which passes it to the backend of this extension only.
const rlock = (() => {
  const waiting = new Map();
  const fresh = [];
  let next = 1;
  const call = (method, path, body) =>
    new Promise((resolve, reject) => {
      const id = next++;
      waiting.set(id, { resolve, reject });
      parent.postMessage({ rlock: 1, id, method, path, body }, "*");
    });
  addEventListener("message", (event) => {
    const m = event.data;
    if (event.source !== parent || !m || m.rlock !== 1) return;
    if (m.refresh) return fresh.forEach((f) => f());
    const asked = waiting.get(m.id);
    if (!asked) return;
    waiting.delete(m.id);
    if (m.ok) asked.resolve(m.data);
    else asked.reject(new Error(m.error || "the request failed"));
  });
  const tell = () => parent.postMessage({ rlock: 1, height: Math.ceil(document.documentElement.getBoundingClientRect().height) }, "*");
  if (typeof ResizeObserver === "function") new ResizeObserver(tell).observe(document.documentElement);
  addEventListener("load", tell);
  return {
    ...FRAME,
    root: document.getElementById("root"),
    get: (path) => call("GET", path),
    post: (path, body) => call("POST", path, body),
    // onRefresh calls f every few seconds while the dashboard is in view.
    onRefresh: (f) => fresh.push(f),
  };
})();
