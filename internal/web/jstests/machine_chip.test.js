// Tests for static/machine-chip.js, run by `node --test`.
const test = require("node:test");
const assert = require("node:assert/strict");
const { machineChip, BADGE_COLORS } = require("../static/machine-chip.js");

test("machineChip names the machine and links to the launcher's list", () => {
  assert.deepEqual(machineChip({ app: "unky-mo", name: "buttercup" }), {
    name: "buttercup", badge: null, href: "/hub?stay=1", title: "buttercup: switch machine",
  });
});

test("machineChip without a hello still links back", () => {
  for (const hello of [null, undefined, {}, { name: "" }, { name: 5 }]) {
    assert.deepEqual(machineChip(hello), { name: "Machines", badge: null, href: "/hub?stay=1", title: "Your machines" });
  }
});

test("machineChip keeps a badge with a known color", () => {
  assert.deepEqual(machineChip({ name: "GCP", badge: { text: "read-only", color: "blue" } }).badge, { text: "read-only", color: "blue" });
  for (const c of BADGE_COLORS) assert.equal(machineChip({ name: "x", badge: { text: "b", color: c } }).badge.color, c);
});

test("machineChip turns an unknown color gray and drops a badge without text", () => {
  assert.deepEqual(machineChip({ name: "x", badge: { text: "prod", color: "teal; x" } }).badge, { text: "prod", color: "gray" });
  assert.equal(machineChip({ name: "x", badge: { text: "", color: "red" } }).badge, null);
  assert.equal(machineChip({ name: "x", badge: "read-only" }).badge, null);
});

test("machineChip caps what a machine can put in the header", () => {
  const chip = machineChip({ name: "n".repeat(100), badge: { text: "b".repeat(100), color: "red" } });
  assert.equal(chip.name.length, 40);
  assert.equal(chip.badge.text.length, 24);
});
