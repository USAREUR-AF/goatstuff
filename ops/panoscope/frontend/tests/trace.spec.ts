// SPDX-License-Identifier: Apache-2.0
//
// The feed trace page: it draws what `/api/trace` answers, one row per site,
// and never turns missing evidence into a healthy answer.

import { test, expect, type Page } from "@playwright/test";
import { stateOf, verdict } from "../web/src/trace.js";

function site(name: string, state: string, more: Record<string, unknown> = {}) {
  return {
    site: name, state, reason: `why ${state}`, asked: [], catch_all: [],
    arrived: {}, arrived_unattributed: 0, ...more,
  };
}

function report(sites: ReturnType<typeof site>[], published_at = ["north"]) {
  return { key: "acme/radar/v1", published_at, window_secs: 10, generated_at_ms: 1, sites };
}

const EVERY_STATE = report([
  site("north", "green", {
    asked: [{ key: "acme/**", by: "store" }],
    arrived: { north: 12 },
    reason: "arriving from north",
  }),
  site("south", "amber", {
    asked: [{ key: "acme/radar/v1", by: "subscriber" }],
    reason: "the request reached north; nothing arrived in the window",
  }),
  site("east", "red", {
    asked: [{ key: "acme/radar/*", by: "subscriber" }],
    reason: "the request is not in the router table at north",
  }),
  site("west", "grey", { reason: "the router did not answer" }),
  site("depot", "not_asked", {
    catch_all: ["**"],
    reason: "nothing at this site asks for the key",
  }),
]);

/** Answer `/api/trace` and record what the page asked for. */
async function backend(page: Page, status: number, body: unknown): Promise<URL[]> {
  const seen: URL[] = [];
  await page.route("**/api/trace?*", async (route) => {
    seen.push(new URL(route.request().url()));
    await route.fulfill(
      typeof body === "string" ? { status, body } : { status, json: body },
    );
  });
  return seen;
}

test("the verdict puts a known failure before an unknown", () => {
  const of = (...states: string[]) =>
    verdict(report(states.map((s, i) => site(`s${i}`, s)))).text;
  expect(of("green", "not_asked")).toBe("Arriving at every site that asks for it");
  expect(of("red", "grey")).toBe("Not arriving at s0; could not be determined at s1");
  expect(of("green", "amber")).toBe("Not arriving at s1");
  expect(of("green", "grey")).toBe("Could not be determined at s1");
  expect(of("green", "later_state")).toBe("Could not be determined at s1");
  expect(of("not_asked")).toBe("No site asks for this key");
  expect(of()).toBe("Could not be determined: no site answered");
});

test("a state the page does not know keeps its name and is not green", () => {
  expect(stateOf("later_state").label).toBe("later_state");
  expect(stateOf("later_state").color).toBe("trace-unknown");
  expect(stateOf("constructor").label).toBe("constructor");
});

test("a link with a key runs one trace and draws every site", async ({ page }) => {
  const seen = await backend(page, 200, EVERY_STATE);
  await page.goto("/trace?key=acme%2Fradar%2Fv1&home=north");
  await expect(page.locator("#trace-verdict")).toHaveText("Not arriving at south, east; could not be determined at west");
  await expect(page.locator("#trace-rows tr")).toHaveCount(5);
  expect(seen).toHaveLength(1);
  expect(seen[0].searchParams.get("key")).toBe("acme/radar/v1");
  expect(seen[0].searchParams.get("home")).toBe("north");

  const north = page.locator('tr[data-site="north"]');
  await expect(north).toContainText("arriving");
  await expect(north).toContainText("store acme/**");
  await expect(north).toContainText("12 from north");
  await expect(page.locator('tr[data-site="west"]')).toContainText("the router did not answer");
  await expect(page.locator('tr[data-site="depot"]')).toContainText("catch-all **: sees this site only");
  await expect(page.locator(".page-nav a.active")).toHaveText("TRACE");
});

test("nothing is traced until a person asks, and the address then names the trace", async ({ page }) => {
  const seen = await backend(page, 200, report([site("north", "green")]));
  await page.goto("/trace");
  await expect(page.locator("#trace-result")).toBeHidden();
  expect(seen).toHaveLength(0);
  await page.fill("#trace-key", "acme/**");
  await page.selectOption("#trace-window", "30");
  await page.click("#trace-run");
  await expect(page.locator("#trace-verdict")).toHaveText("Arriving at every site that asks for it");
  expect(seen).toHaveLength(1);
  expect(seen[0].searchParams.get("window_s")).toBe("30");
  expect(new URL(page.url()).searchParams.get("key")).toBe("acme/**");
});

test("a refused trace shows the server's reason and no earlier answer", async ({ page }) => {
  await backend(page, 200, EVERY_STATE);
  await page.goto("/trace?key=acme/radar/v1");
  await expect(page.locator("#trace-result")).toBeVisible();
  await page.unroute("**/api/trace?*");
  await backend(page, 403, "viewer scope does not cover this key (ADR 1073)");
  await page.click("#trace-run");
  await expect(page.locator("#trace-status")).toContainText("viewer scope does not cover this key");
  await expect(page.locator("#trace-result")).toBeHidden();
  await expect(page.locator("#trace-run")).toBeEnabled();
});

test("text from the fabric is drawn as text", async ({ page }) => {
  const markup = "<img src=x onerror=alert(1)>";
  await backend(page, 200, report([site("north", "grey", { reason: markup })]));
  await page.goto("/trace?key=acme/radar/v1");
  await expect(page.locator(".trace-why")).toHaveText(markup);
  await expect(page.locator("#trace-rows img")).toHaveCount(0);
});

for (const width of [1440, 900, 390]) {
  test(`the page never scrolls sideways at ${width} px`, async ({ page }, info) => {
    await backend(page, 200, EVERY_STATE);
    await page.setViewportSize({ width, height: 800 });
    await page.goto("/trace?key=acme/radar/v1");
    await expect(page.locator("#trace-rows tr")).toHaveCount(5);
    const extra = await page.evaluate(
      () => document.querySelector("#main")!.scrollWidth - document.querySelector("#main")!.clientWidth,
    );
    expect(extra).toBe(0);
    // Every page link stays inside the window.
    const nav = await page.locator(".page-nav a").last().boundingBox();
    expect(nav!.x + nav!.width).toBeLessThanOrEqual(width);
    await info.attach(`trace-${width}`, { body: await page.screenshot(), contentType: "image/png" });
  });
}
