// Demo frontend. The bug: formatDate() sends DD-MM-YYYY, the API wants ISO.
const params = new URLSearchParams(location.search);
// ?api=PORT points the page at an API on another port (go run ./examples/demo -api ...).
const API = "http://localhost:" + (params.get("api") || "8089");
const FIXED = params.has("fixed");
// A fake, expired session token so Devpeek's JWT redaction has something to show.
const TOKEN =
  "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJhdWQiOiJkZW1vLWFwaSIsImV4cCI6MTcwMDAwMDAwMCwic3ViIjoiMTIifQ.ZGVtby1zaWduYXR1cmUtbm90LXJlYWw";

async function request(method, path, body) {
  const res = await fetch(API + path, {
    method,
    headers: { "Content-Type": "application/json", Authorization: "Bearer " + TOKEN },
    body: body ? JSON.stringify(body) : undefined,
  });
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(data.error || res.status + " " + res.statusText);
  return data;
}

function formatDate(iso) {
  if (FIXED) return iso; // the fix: send YYYY-MM-DD as the API expects
  const [y, m, d] = iso.split("-");
  return `${d}-${m}-${y}`; // BUG: API expects YYYY-MM-DD
}

function show(msg, ok) {
  const el = document.getElementById("status");
  el.textContent = msg;
  el.className = ok ? "ok" : "err";
}

async function handleSave() {
  const payload = {
    display_name: document.getElementById("name").value,
    dob: formatDate(document.getElementById("dob").value),
  };
  try {
    await request("PATCH", "/api/profile", payload);
    show("Profile saved.", true);
  } catch (err) {
    console.error("Saving profile failed:", err.message);
    show("Could not save profile: " + err.message, false);
  }
}

async function loadPartnerData() {
  try {
    await fetch(API + "/api/no-cors");
  } catch (err) {
    console.error("Partner data failed:", err.message);
  }
}

// "Load team" has three problems `devpeek doctor` points out:
// the user list is fetched twice, each user is fetched one by one (N+1),
// and /api/stats is slow.
async function loadTeam() {
  const [users] = await Promise.all([request("GET", "/api/users"), request("GET", "/api/users")]);
  for (const u of users) {
    await request("GET", "/api/users/" + u.id);
  }
  await request("GET", "/api/stats");
  show("Team loaded: " + users.length + " people.", true);
}

// Live updates over a WebSocket (try: devpeek ws).
let socket;
function connectLive() {
  socket = new WebSocket(API.replace("http", "ws") + "/api/live");
  socket.onopen = () => socket.send(JSON.stringify({ type: "subscribe", channel: "profile" }));
  socket.onmessage = (ev) => {
    const msg = JSON.parse(ev.data);
    if (msg.type === "notification") console.info("live:", msg.text);
  };
}

document.getElementById("save").addEventListener("click", async () => {
  await handleSave();
  if (socket && socket.readyState === WebSocket.OPEN) socket.send(JSON.stringify({ type: "profile_saved" }));
});
document.getElementById("cors").addEventListener("click", loadPartnerData);
document.getElementById("team").addEventListener("click", loadTeam);
// "Invite teammate": BUG: team_id comes from a <select>, so it's the string
// "7", and sendEmail should be send_email. Try: devpeek contract --go .
async function invite() {
  const body = FIXED
    ? { email: "kai@example.test", role: "member", team_id: 7, send_email: true }
    : { email: "kai@example.test", role: "member", team_id: "7", sendEmail: true };
  try {
    await request("POST", "/api/invites", body);
    show("Invitation sent.", true);
  } catch (err) {
    show("Could not invite: " + err.message, false);
  }
}
document.getElementById("invite").addEventListener("click", invite);

// "Export" crashes the API (a Go panic): devpeek inspect shows the stack.
document.getElementById("export").addEventListener("click", async () => {
  try {
    await request("GET", "/api/export");
  } catch (err) {
    show("Export failed: " + err.message, false);
  }
});
connectLive();

// Initial page data.
request("GET", "/api/users").then(() => request("GET", "/api/users/12"));

// For automated runs: ?autosave=1 acts like a user after load: edits the
// date field, then clicks the buttons (Devpeek records these as actions).
if (params.has("autosave")) {
  setTimeout(() => {
    const dob = document.getElementById("dob");
    dob.value = "1995-12-11";
    dob.dispatchEvent(new Event("change", { bubbles: true }));
    ["save", "cors", "team", "invite", "export"].forEach((id, i) => setTimeout(() => document.getElementById(id).click(), 400 * i));
  }, 300);
}
