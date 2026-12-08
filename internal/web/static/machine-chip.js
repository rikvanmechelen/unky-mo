// The machine chip in each page's header (docs/plans/machine-switch.md):
// which machine this is (its [web] name and badge, from /api/hub/hello) and
// the way back to the launcher's list. Inside the installed app's frame,
// embed.js turns the click into "show the machines". machineChip is the
// pure part, tested in jstests/machine_chip.test.js.

const BADGE_COLORS = ["gray", "blue", "green", "yellow", "red", "purple"];

// machineChip turns a hello into what the chip shows. A machine that
// doesn't answer (or an old one) still gets a "Machines" link.
function machineChip(hello) {
  const name = hello && typeof hello.name === "string" ? hello.name.trim().slice(0, 40) : "";
  const b = hello && hello.badge;
  let badge = null;
  if (b && typeof b === "object" && typeof b.text === "string" && b.text.trim()) {
    badge = { text: b.text.trim().slice(0, 24), color: BADGE_COLORS.includes(b.color) ? b.color : "gray" };
  }
  if (!name) return { name: "Machines", badge: null, href: "/hub?stay=1", title: "Your machines" };
  return { name, badge, href: "/hub?stay=1", title: `${name}: switch machine` };
}

// drawMachineChip fills an <a data-machine-chip> with the chip.
function drawMachineChip(a, chip) {
  a.textContent = "";
  a.href = chip.href;
  a.title = chip.title;
  const name = document.createElement("span");
  name.className = "machine-chip__name";
  name.textContent = chip.name;
  a.append(name);
  if (chip.badge) {
    const badge = document.createElement("span");
    badge.className = `machine-badge machine-badge--${chip.badge.color}`;
    badge.textContent = chip.badge.text;
    a.append(badge);
  }
}

if (typeof document === "object") {
  document.addEventListener("DOMContentLoaded", async () => {
    const chips = document.querySelectorAll("[data-machine-chip]");
    if (!chips.length) return;
    let hello = null;
    try {
      const res = await fetch("/api/hub/hello", { cache: "no-store" });
      if (res.ok) hello = await res.json();
    } catch {
      hello = null;
    }
    const chip = machineChip(hello);
    for (const a of chips) drawMachineChip(a, chip);
  });
}

if (typeof module === "object" && module.exports) {
  module.exports = { machineChip, BADGE_COLORS };
}
