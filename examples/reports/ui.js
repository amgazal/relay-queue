const $ = s => document.querySelector(s);
const message = $('[role=status]');
function line(tag, text) {
  const el = document.createElement(tag);
  el.textContent = text;
  return el;
}
async function action(path, body) {
  try {
    const r = await fetch(path, {
      method: "POST",
      headers: {
        "X-Reports": "1"
      },
      body: JSON.stringify(body)
    });
    if (!r.ok) throw Error();
    const result = await r.json();
    message.textContent = result.id ? "Request accepted · " + result.id : "Schedule paused";
    await refresh();
  } catch {
    message.textContent = "Check Relay and reconcile unconfirmed requests before retrying.";
  }
}
$("form").onsubmit = e => {
  e.preventDefault();
  action("/request", {
    mode: $("#mode").value
  });
};
let previous = "";
async function refresh() {
  try {
    const response = await fetch("/state");
    if (!response.ok) throw Error();
    const text = await response.text();
    if (message.textContent === "Disconnected. Retrying…") message.textContent = "";
    if (previous === text) return;
    const data = JSON.parse(text);
    previous = text;
    for (const key of ["requests", "reports"]) {
      const target = $("#" + key);
      target.replaceChildren();
      if (!data[key].length) target.append(line("p", "Nothing yet"));
      for (const row of data[key]) {
        const card = line("article", "");
        if (row.csv) {
          card.append(line("strong", row.n + (row.n === 1 ? " delivery" : " deliveries") + " · 1 report"), line("small", row.created + " UTC · " + row.id), line("pre", row.csv));
          const download = line("a", "Download CSV");
          download.href = "data:text/csv;charset=utf-8," + encodeURIComponent(row.csv);
          download.download = "sales-" + row.id + ".csv";
          card.append(download);
        } else {
          card.append(line("strong", row.mode + " · " + row.status), line("small", row.relay_id || row.id));
          if (row.attempts != null) card.append(line("small", "Attempts " + row.attempts));
          if (row.status === "active") {
            const pause = line("button", "Pause schedule");
            pause.onclick = () => {
              if (confirm("Pause future reports?")) action("/pause", {
                id: row.relay_id
              });
            };
            card.append(pause);
          }
        }
        target.append(card);
      }
    }
  } catch {
    message.textContent = "Disconnected. Retrying…";
    previous = "";
  }
}
async function poll() {
  await refresh();
  setTimeout(poll, 1800);
}
poll();
