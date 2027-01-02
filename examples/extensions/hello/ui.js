// The page of the hello extension. It runs in a frame that can reach nothing
// but rlock.get and rlock.post, which go to the http call of hello.sh.
const line = document.createElement("p");
rlock.root.append(line);

async function show() {
  try {
    const { last, greeting } = await rlock.get("last");
    line.className = last ? "" : "muted";
    line.textContent = last ? `${greeting}, ${last}!` : "Nobody was greeted yet.";
  } catch (err) {
    line.className = "bad";
    line.textContent = err.message;
  }
}

// The view has a form. The panel on the Now page only shows the last greeting.
if (rlock.kind === "view") {
  const form = document.createElement("form");
  const name = Object.assign(document.createElement("input"), { placeholder: "A name", ariaLabel: "Name" });
  const button = Object.assign(document.createElement("button"), { type: "button", textContent: "Greet" });
  const greet = async () => {
    try {
      await rlock.post("greet", { name: name.value });
      name.value = "";
    } catch (err) {
      line.className = "bad";
      line.textContent = err.message;
      return;
    }
    show();
  };
  button.addEventListener("click", greet);
  name.addEventListener("keydown", (event) => event.key === "Enter" && greet());
  form.append(name, button);
  rlock.root.append(form);
}

rlock.onRefresh(show);
show();
