async ({ page, browser }) => {
  const run = __RUN__;
  if (run.userAgent) {
    const context = await browser.newContext({ userAgent: run.userAgent });
    page = await context.newPage();
  }
  if (run.viewport) await page.setViewportSize(run.viewport);
  if (run.stepTimeout) page.setDefaultTimeout(run.stepTimeout);

  const first = (selector) => page.locator(selector).first();
  const extract = ({ rows, fields }) => {
    const scopes = rows ? Array.from(document.querySelectorAll(rows)) : [document];
    return scopes.map((scope) => {
      const out = {};
      for (const [name, field] of Object.entries(fields)) {
        const el = field.selector ? scope.querySelector(field.selector) : (scope === document ? document.body : scope);
        if (!el) { out[name] = null; continue; }
        out[name] = field.attribute ? el.getAttribute(field.attribute) : (el.innerText ?? el.textContent ?? "").trim();
      }
      return out;
    });
  };
  const base64 = (bytes) => {
    let text = "";
    for (let i = 0; i < bytes.length; i += 8192) text += String.fromCharCode(...bytes.subarray(i, i + 8192));
    return btoa(text);
  };
  const actions = {
    goto: async (s) => { await page.goto(s.url, { waitUntil: "load" }); },
    click: (s) => first(s.selector).click(),
    fill: (s) => first(s.selector).fill(s.value ?? ""),
    press: (s) => first(s.selector).press(s.key),
    waitFor: (s) => first(s.selector).waitFor(),
    text: (s) => first(s.selector || "body").innerText(),
    html: (s) => (s.selector ? first(s.selector).evaluate((el) => el.outerHTML) : page.content()),
    extract: async (s) => {
      const rows = await page.evaluate(extract, { rows: s.selector ?? "", fields: s.fields });
      return s.selector ? rows : rows[0];
    },
    screenshot: async (s) => base64(await page.screenshot({ fullPage: !!s.fullPage, type: "png" })),
  };

  const results = {};
  for (const [i, step] of run.steps.entries()) {
    try {
      const value = await actions[step.action](step);
      if (value !== undefined && value !== null) results[step.name || step.action] = value;
    } catch (err) {
      throw new Error(`step ${i} (${step.action}): ${err.message}`);
    }
  }
  return { url: page.url(), title: await page.title(), results };
}
