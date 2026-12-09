import { expect, PluginFixture } from '@grafana/plugin-e2e';
import { Locator, Page } from 'playwright';
import { waitForQueriesToFinish } from '../playwright/fixtures/waitForQueriesToFinish';
import { refreshPanel } from '../playwright/fixtures/refreshPanel';
import { test } from '../playwright/fixtures/patchNavigationStrategy';
import { addPanel as addPanelHelper } from '../playwright/fixtures/addPanel';
import { isCdfResponse } from '../playwright/fixtures/isCdfResponse';
import semver from 'semver';

function addQueryButton(page: Page, grafanaVersion: string, legacyButton: Locator) {
  return semver.gte(grafanaVersion, '13.4.0')
    ? page.getByRole('button', { name: 'Add query', exact: true })
    : legacyButton;
}

const expectedTs = [
  '59.9139-10.7522-current.clouds',
  '59.9139-10.7522-current.feels_like',
  '59.9139-10.7522-current.humidity',
  '59.9139-10.7522-current.pressure',
  '59.9139-10.7522-current.temp',
  '59.9139-10.7522-current.wind_speed',
  '59.9139-10.7522-current.visibility',
  '59.9139-10.7522-current.uvi'
].sort();

/**
 * Shared setup for CogniteTimeSeries tests: sets viewport, navigates to a new
 * panel, selects the datasource, clicks the CogniteTimeSeries tab, and picks
 * the first CogniteTimeSeries/cdf_cdm view.
 *
 * Returns { panelEditPage, editorRow, option } for further test-specific steps.
 */
async function setupCogniteTimeSeriesPanel({
  readProvisionedDataSource: readDS,
  readProvisionedDashboard: readDash,
  gotoDashboardPage: gotoDash,
  selectors,
  page,
  grafanaVersion,
}: Pick<
  PluginFixture,
  'readProvisionedDataSource' | 'readProvisionedDashboard' | 'gotoDashboardPage' | 'selectors' | 'grafanaVersion'
> & { page: Page }) {
  await page.setViewportSize({ width: 1920, height: 1080 });

  const ds = await readDS({ fileName: 'datasources.yml' });
  const dashboard = await readDash({ fileName: 'weather-station.json' });
  const dashboardPage = await gotoDash(dashboard);

  const panelEditPage = await addPanelHelper(dashboardPage, page, grafanaVersion);
  await panelEditPage.datasource.set(ds.name);

  const editorRow = panelEditPage.getQueryEditorRow("A");

  // Wait for Time series tab to appear after datasource selection
  const timeSeriesTab = editorRow.getByText('Time series', { exact: true }).first();
  await expect(timeSeriesTab).toBeVisible();
  await timeSeriesTab.click();

  const viewField = editorRow.locator('label:has-text("View")').locator('..');
  const viewDropdown = viewField.locator('input').first();
  await viewDropdown.click();

  const option = selectors.components.Select.option;
  const cogniteTimeSeriesOption = panelEditPage
    .getByGrafanaSelector(option)
    .filter({ hasText: /CogniteTimeSeries.*cdf_cdm/i });

  // Wait for the view options to load from the container inspect API
  await expect(cogniteTimeSeriesOption.first()).toBeVisible({ timeout: 10000 });
  await cogniteTimeSeriesOption.first().click();

  return { panelEditPage, editorRow, option, dashboardPage };
}

/**
 * Searches for and selects a timeseries by external ID in the CogniteTimeSeries
 * search dropdown. Waits for the search result to appear before clicking.
 */
async function searchAndSelectTimeSeries(
  page: Page,
  editorRow: ReturnType<Awaited<ReturnType<typeof setupCogniteTimeSeriesPanel>>['panelEditPage']['getQueryEditorRow']>,
  panelEditPage: Awaited<ReturnType<typeof setupCogniteTimeSeriesPanel>>['panelEditPage'],
  option: string,
  searchTerm: string,
  queryLetter = 'A',
) {
  const searchInput = editorRow.locator(`input[id="cognite-timeseries-search-${queryLetter}"]`);
  await searchInput.click();
  await searchInput.fill(searchTerm);

  await waitForQueriesToFinish(page);

  const escaped = searchTerm.replace(/\./g, '\\.');
  const tsOption = panelEditPage
    .getByGrafanaSelector(option)
    .filter({ hasText: new RegExp(escaped, 'i') })
    .first();
  await expect(tsOption).toBeVisible({ timeout: 10000 });
  await tsOption.click();
}

test('Panel with asset subtree queries rendered OK', async ({ selectors, readProvisionedDataSource, gotoDashboardPage, readProvisionedDashboard, page, grafanaVersion }) => {
  test.setTimeout(60000);
  const ds = await readProvisionedDataSource({ fileName: 'datasources.yml' });
  const dashboard = await readProvisionedDashboard({ fileName: 'weather-station.json' });
  const dashboardPage = await gotoDashboardPage(dashboard);

  const panelEditPage = await addPanelHelper(dashboardPage, page, grafanaVersion);
  await panelEditPage.datasource.set(ds.name);

  const editorRow = panelEditPage.getQueryEditorRow("A");

  await editorRow.getByText('Time series from asset').click();

  // Collect all /timeseries/data/latest responses via page.on so we never miss one
  // regardless of timing. waitForResponse with a fixed timeout can be missed if the
  // response fires while the test is blocked on a UI interaction or waitForQueriesToFinish.
  // eslint-disable-next-line @typescript-eslint/no-explicit-any
  const latestResponses: any[] = [];
  page.on('response', (response) => {
    if (isCdfResponse('/timeseries/data/latest')(response)) {
      latestResponses.push(response);
    }
  });

  const combobox = editorRow.getByRole('combobox', { name: 'Asset Tag' });
  const option = selectors.components.Select.option;

  // In Grafana 13's scene-based inline editor, the combobox can be reset by a concurrent
  // async re-render after the selection is made. Retry until the value actually sticks.
  // We detect success by checking the combobox's parent container for the selected text.
  for (let attempt = 0; attempt < 3; attempt++) {
    await combobox.click();
    await expect(panelEditPage.getByGrafanaSelector(option).first()).toBeVisible({ timeout: 10000 });
    await panelEditPage.getByGrafanaSelector(option).filter({ hasText: 'Locations' }).first().click();
    // Wait for the dropdown to dismiss
    await expect(panelEditPage.getByGrafanaSelector(option)).toHaveCount(0, { timeout: 5000 });
    // Verify the selected value is actually shown in the combobox container
    const selected = await combobox.locator('..').filter({ hasText: 'Locations' }).isVisible().catch(() => false);
    if (selected) break;
  }

  const includeSubAssets = editorRow.getByLabel('Include sub-assets').nth(1);
  await includeSubAssets.check({ force: true });
  await expect(includeSubAssets).toBeChecked();

  const includeTs = editorRow.getByLabel('Include sub-timeseries').nth(1);
  await expect(includeTs).toBeChecked();

  const latestValue = editorRow.getByLabel('Latest value').nth(1);
  await latestValue.check({ force: true });
  await expect(latestValue).toBeChecked();

  // Grafana 13 scene-based dashboards process query-option changes asynchronously.
  // The deferred query (data/latest) reliably fires within ~2 seconds of the last
  // state change, but only if the browser gets idle time to process its microtask
  // queue. waitForQueriesToFinish's repeated DOM-polling can starve that execution.
  // Pause here first so the response is captured before we start any other checks.
  await page.waitForTimeout(2500);

  await waitForQueriesToFinish(page);

  // Verify that /timeseries/data/latest was actually called with the expected series
  expect(latestResponses.length).toBeGreaterThan(0);
  const lastResponse = latestResponses[latestResponses.length - 1];
  expect(lastResponse.ok()).toBe(true);
  const json = await lastResponse.json();
  // eslint-disable-next-line @typescript-eslint/no-explicit-any
  const externalIds = [...(json.items ?? []).map(({ externalId }: any) => externalId)].sort();
  expect(externalIds).toEqual(expectedTs);

  await expect.poll(async () => {
    const panelContent = panelEditPage.panel.locator;
    // Time series visualization (Grafana < 13): series appear as clickable legend buttons.
    // Matched by text: the color swatch next to each is a button named after the series
    // too ("Edit color for ..."), but it has no text, and the label button's accessible
    // name may not be the series name.
    const buttons = await panelContent
      .getByRole('button')
      .filter({ hasText: /59\.9139-10\.7522/ })
      .allInnerTexts();
    if (buttons.length > 0) return buttons.sort();
    // Grafana 13 inline editor may use a Stat visualization: series appear as plain text
    const textElems = await panelContent.getByText(/59\.9139-10\.7522/).allInnerTexts();
    return [...new Set(textElems.filter(t => /59\.9139-10\.7522/.test(t)).map(t => t.trim()))].sort();
  }, { timeout: 10000 }).toEqual(expectedTs);
});

test('"Timeseries custom query" multiple ts OK', async ({ selectors, readProvisionedDataSource, gotoDashboardPage, readProvisionedDashboard, page, grafanaVersion }) => {
  test.setTimeout(90_000);
  // Grafana 13's inline panel editor overlaps the viz picker with the panel
  // header at the default viewport size, intercepting clicks.
  await page.setViewportSize({ width: 1920, height: 1080 });
  const ds = await readProvisionedDataSource({ fileName: 'datasources.yml' });
  const dashboard = await readProvisionedDashboard({ fileName: 'weather-station.json' });
  const dashboardPage = await gotoDashboardPage(dashboard);

  const tsExternalIds = [
    '59.9139-10.7522-current.humidity',
    '59.9139-10.7522-current.pressure',
    '59.9139-10.7522-current.temp',
  ].sort();

  const panels = ['A', 'B', 'C'];
  const units = ['percent', 'hPa', 'Kelvin'];

  const panelEditPage = await addPanelHelper(dashboardPage, page, grafanaVersion);
  await panelEditPage.datasource.set(ds.name);

  await panelEditPage.setVisualization('Table');

  const addQuery = addQueryButton(page, grafanaVersion, panelEditPage.getByGrafanaSelector(selectors.components.QueryTab.addQuery));
  for (const [index, tsExternalId] of tsExternalIds.entries()) {
    if (index > 0) {
      await addQuery.click();
    }
    const editorRow = panelEditPage.getQueryEditorRow(panels[index]);

    await editorRow.getByText('Time series custom query').click();

    await editorRow.getByRole('textbox', { name: 'Query' }).fill(`ts{externalId="${tsExternalId}"}`);

    await editorRow.getByRole('combobox', { name: 'Aggregation' }).click();
    const option = selectors.components.Select.option;

    await panelEditPage.getByGrafanaSelector(option).filter({ hasText: 'Interpolation' }).first().click();

    await editorRow.getByRole('textbox', { name: 'Label' }).fill(`{{externalId}}-{{unit}}`);
    // Granularity: Fixed, then the value, applied when the field loses focus.
    await editorRow.getByRole('radio', { name: 'Fixed' }).click();
    const granularity = editorRow.locator(`input[id="granularity-${panels[index]}"]`);
    await granularity.fill('1d');
    await granularity.blur();
  }

  await waitForQueriesToFinish(page);
  await expect(refreshPanel(panelEditPage, page, grafanaVersion, { waitForResponsePredicateCallback: isCdfResponse('/timeseries/synthetic/query') })).toBeOK();

  if (semver.gte(grafanaVersion, '13.4.0')) {
    await page.getByRole('button', { name: 'Add transformation', exact: true }).click();
  } else {
    await page.getByRole('tab', { name: /Transform/ }).click();
    if (semver.gte(grafanaVersion, '10.2.0')) {
      await page.getByTestId('data-testid add transformation button').click();
    }
  }

  await page.getByRole('button', { name: 'Join by field' }).click();

  const tsWithUnits = tsExternalIds.map((ts, i) => `${ts}-${units[i]}`);
  await expect(panelEditPage.panel.fieldNames).toContainText(tsWithUnits);
});


test('"Event query" as table is OK', async ({ page, gotoDashboardPage, readProvisionedDashboard, grafanaVersion }) => {
  const dashboard = await readProvisionedDashboard({ fileName: 'weather-station.json' });
  const dashboardPage = await gotoDashboardPage(dashboard);
  const EVENTS_QUERY_PANEL_ID = '3';
  const panelEditPage = await dashboardPage.gotoPanelEditPage(EVENTS_QUERY_PANEL_ID)

  // The test_event fixtures in the CDF project have fixed timestamps, so the dashboard's
  // relative time range (now-1y) eventually stops matching them. Pin the window to a
  // superset of the one that was current on the last green run (2026-05-12), when the
  // events matched; the extra padding keeps it a superset in any local timezone.
  await panelEditPage.timeRange.set({ from: '2025-05-01 00:00:00', to: '2026-05-14 00:00:00' });

  await expect(panelEditPage.panel.fieldNames).toContainText(["externalId", "description", "startTime", "endTime"]);

  const deleteColumnButtonPattern = /event-remove-col-/;
  while (await page.getByTestId(deleteColumnButtonPattern).count() !== 1) {
    await page.getByTestId(deleteColumnButtonPattern).last().click();
  }

  const query = `
    {
      "prefix": {
          "property": ["externalId"],
          "value": "test_event (1"
      }
    }`;

  if (semver.gte(grafanaVersion, '10.2.0')) {
    await page.getByTestId(/Code editor container/).getByRole("textbox").first().fill(query);
  } else {
    await page.getByLabel(/Code editor container/).getByRole("textbox").first().fill(query);
  }

  await waitForQueriesToFinish(page);
  await expect(refreshPanel(panelEditPage, page, grafanaVersion, { waitForResponsePredicateCallback: isCdfResponse('/events/list') })).toBeOK();


  await expect(panelEditPage.panel.fieldNames).toHaveText("externalId");
  await expect(panelEditPage.panel.fieldNames).not.toContainText(["description", "startTime", "endTime"]);

  const EXPECTED_EVENT_PREFIX_PATTERN = /test_event \(1/;
  const EXCLUDED_EVENT_PATTERN = /test_event \(2-9/;

  const validateCellTexts = (cellTexts: string[]) => {
    const eventCells = cellTexts.filter(text => text && text.includes('test_event'));
    const hasExpectedEvents = eventCells.length > 0 && eventCells.some(text => EXPECTED_EVENT_PREFIX_PATTERN.test(text));
    const hasNoExcludedEvents = !eventCells.some(text => EXCLUDED_EVENT_PATTERN.test(text));
    return cellTexts.length && hasExpectedEvents && hasNoExcludedEvents;
  };

  await expect.poll(async () => {
    let cellTexts: string[] = [];

    try {
      cellTexts = await panelEditPage.panel.data.allInnerTexts();
    } catch (e) {
      // Selector may not work in all Grafana versions
    }

    if (cellTexts.length === 0) {
      try {
        const tableCells = await page.locator('table td, table th').allInnerTexts();
        cellTexts = tableCells;
      } catch (e) {
        // Table selector may not work in all cases
      }
    }

    if (cellTexts.length === 0) {
      try {
        const panelText = await panelEditPage.panel.locator.textContent();
        if (panelText) {
          cellTexts = panelText.split(/(?=test_event)/).filter(text => text.includes('test_event'));
        }
      } catch (e) {
        // Final fallback failed
      }
    }

    return validateCellTexts(cellTexts);
  }, { timeout: 10000 }).toBeTruthy();
});

test('"Event query" can open Help panel', async ({ page, gotoDashboardPage, readProvisionedDashboard }) => {
  const dashboard = await readProvisionedDashboard({ fileName: 'weather-station.json' });
  const dashboardPage = await gotoDashboardPage(dashboard);
  const EVENTS_QUERY_PANEL_ID = '3';

  await dashboardPage.gotoPanelEditPage(EVENTS_QUERY_PANEL_ID)

  await page.getByTestId(/event-query-help/).click();

  await expect(dashboardPage).toHaveAlert('info', { hasText: 'Event query syntax help' });
});

test('"CogniteTimeSeries" tab can be selected and search works', async ({ selectors, readProvisionedDataSource, gotoDashboardPage, readProvisionedDashboard, page, grafanaVersion }) => {
  const { editorRow } = await setupCogniteTimeSeriesPanel({
    readProvisionedDataSource,
    readProvisionedDashboard,
    gotoDashboardPage,
    selectors,
    page,
    grafanaVersion,
  });

  const viewField = editorRow.locator('label:has-text("View")').locator('..');
  await expect(viewField).toBeVisible();

  const searchInput = editorRow.locator('input[id="cognite-timeseries-search-A"]');
  await expect(searchInput).toBeVisible();

  const aggregationField = editorRow.locator('label:has-text("Aggregation")').locator('..');
  const aggregationValue = aggregationField.getByText('Average');
  await expect(aggregationValue).toBeVisible();

  // Auto by default, with no fixed value to type.
  await expect(editorRow.getByRole('radio', { name: 'Auto', exact: true })).toBeChecked();

  const labelInput = editorRow.locator('input[id="label-A"]');
  await expect(labelInput).toBeVisible();
});

test('"CogniteTimeSeries" query with selection works', async ({ selectors, readProvisionedDataSource, gotoDashboardPage, readProvisionedDashboard, page, grafanaVersion }) => {
  const { panelEditPage, editorRow, option } = await setupCogniteTimeSeriesPanel({
    readProvisionedDataSource,
    readProvisionedDashboard,
    gotoDashboardPage,
    selectors,
    page,
    grafanaVersion,
  });

  await searchAndSelectTimeSeries(page, editorRow, panelEditPage, option, '59.9139');

  const searchInput = editorRow.locator('input[id="cognite-timeseries-search-A"]');
  await expect(searchInput).not.toHaveText('Search time series by name or description');

  const labelInput = editorRow.locator('input[id="label-A"]');
  await labelInput.clear();
  await labelInput.fill('CDMTS Data');

  await waitForQueriesToFinish(page);
});

test('"CogniteTimeSeries" coarser auto granularity and gap filling reach the request', async ({ selectors, readProvisionedDataSource, gotoDashboardPage, readProvisionedDashboard, page, grafanaVersion }) => {
  const { panelEditPage, editorRow, option } = await setupCogniteTimeSeriesPanel({
    readProvisionedDataSource,
    readProvisionedDashboard,
    gotoDashboardPage,
    selectors,
    page,
    grafanaVersion,
  });

  await searchAndSelectTimeSeries(page, editorRow, panelEditPage, option, '59.9139-10.7522-current.temp');
  await waitForQueriesToFinish(page);

  // React-select options near the viewport edge don't click reliably: type and Enter.
  const autoStep = editorRow.locator('input[id="granularity-auto-A"]');
  await autoStep.click();
  await autoStep.fill('Fewer');
  await autoStep.press('Enter');
  await expect(editorRow.getByText('Fewer points', { exact: true })).toBeVisible();
  await expect(editorRow.getByTestId('granularity-badge-A')).toBeVisible();

  const filled = page.waitForRequest((request) => {
    if (!request.url().endsWith('/timeseries/data/list')) {
      return false;
    }
    const body = request.postDataJSON();
    return body?.items?.[0]?.fill?.limit !== undefined;
  });
  await editorRow.getByRole('radio', { name: '× granularity' }).click();
  const body = (await filled).postDataJSON();

  // The default multiple is 4: the limit is four times the granularity sent.
  const toMs = (value: string) => {
    const [, count, unit] = /^(\d+)([smhd])$/.exec(value)!;
    return Number(count) * { s: 1e3, m: 6e4, h: 3.6e6, d: 8.64e7 }[unit as 's' | 'm' | 'h' | 'd'];
  };
  expect(toMs(body.items[0].fill.limit)).toBe(4 * toMs(body.granularity));
  await expect(editorRow.getByTestId('gap-fill-badge-A')).toHaveText(`= ${body.items[0].fill.limit}`);
});

test('"CogniteTimeSeries" string series offer their own aggregates', async ({ selectors, readProvisionedDataSource, gotoDashboardPage, readProvisionedDashboard, page, grafanaVersion }) => {
  const { panelEditPage, editorRow, option } = await setupCogniteTimeSeriesPanel({
    readProvisionedDataSource,
    readProvisionedDashboard,
    gotoDashboardPage,
    selectors,
    page,
    grafanaVersion,
  });

  // grafana-ts-fixtures:batch_phase, a string series of batch phases.
  await searchAndSelectTimeSeries(page, editorRow, panelEditPage, option, 'batch_phase');
  await waitForQueriesToFinish(page);

  // String and state series start on Raw; the aggregates are offered in Aggregate mode.
  await editorRow.getByRole('radio', { name: 'Aggregate' }).click();
  await waitForQueriesToFinish(page);

  const aggregationInput = editorRow.locator('input[id="aggregation-A"]');
  await aggregationInput.click();
  await expect(panelEditPage.getByGrafanaSelector(option).filter({ hasText: /^Average$/ })).toHaveCount(0);
  const counted = page.waitForResponse(
    (response) =>
      response.url().endsWith('/timeseries/data/list') &&
      response.request().postDataJSON()?.aggregates?.[0] === 'countGood'
  );
  await aggregationInput.fill('Count (good)');
  await aggregationInput.press('Enter');
  expect((await counted).status()).toBe(200);
});

test('"CogniteTimeSeries" state series aggregate by state', async ({ selectors, readProvisionedDataSource, gotoDashboardPage, readProvisionedDashboard, page, grafanaVersion }) => {
  const { panelEditPage, editorRow, option } = await setupCogniteTimeSeriesPanel({
    readProvisionedDataSource,
    readProvisionedDashboard,
    gotoDashboardPage,
    selectors,
    page,
    grafanaVersion,
  });

  // state-ts-real-data:wind_turbine_status, whose state set is wind_turbine_ops.
  await searchAndSelectTimeSeries(page, editorRow, panelEditPage, option, 'wind_turbine_status');
  await waitForQueriesToFinish(page);

  // String and state series start on Raw; the aggregates are offered in Aggregate mode.
  await editorRow.getByRole('radio', { name: 'Aggregate' }).click();
  await waitForQueriesToFinish(page);

  const durations = page.waitForResponse(
    (response) =>
      response.url().endsWith('/timeseries/data/list') &&
      response.request().postDataJSON()?.aggregates?.[0] === 'stateDuration'
  );
  const aggregationInput = editorRow.locator('input[id="aggregation-A"]');
  await aggregationInput.click();
  await aggregationInput.fill('State duration');
  await aggregationInput.press('Enter');
  const response = await durations;
  expect(response.status()).toBe(200);
  expect((await response.json()).items[0].type).toBe('state');
});

test('"CogniteTimeSeries" a string series shows its type and is read raw', async ({ selectors, readProvisionedDataSource, gotoDashboardPage, readProvisionedDashboard, page, grafanaVersion }) => {
  const { panelEditPage, editorRow, option } = await setupCogniteTimeSeriesPanel({
    readProvisionedDataSource,
    readProvisionedDashboard,
    gotoDashboardPage,
    selectors,
    page,
    grafanaVersion,
  });

  // grafana-ts-fixtures:batch_phase, a string series of batch phases.
  const read = page.waitForResponse(
    (response) =>
      response.url().endsWith('/timeseries/data/list') &&
      response.request().postDataJSON()?.items?.[0]?.instanceId?.externalId === 'batch_phase'
  );
  await searchAndSelectTimeSeries(page, editorRow, panelEditPage, option, 'batch_phase');
  const response = await read;

  // Picking it swaps the default Average, which string series do not have, for raw values.
  expect(response.status()).toBe(200);
  expect(response.request().postDataJSON().aggregates).toBeUndefined();
  await expect(editorRow.getByTestId('cognite-timeseries-type-A')).toHaveText('string');
});

test('"CogniteTimeSeries" unit conversion is available for timeseries with units', async ({ selectors, readProvisionedDataSource, gotoDashboardPage, readProvisionedDashboard, page, grafanaVersion }) => {
  const { panelEditPage, editorRow, option } = await setupCogniteTimeSeriesPanel({
    readProvisionedDataSource,
    readProvisionedDashboard,
    gotoDashboardPage,
    selectors,
    page,
    grafanaVersion,
  });

  await searchAndSelectTimeSeries(page, editorRow, panelEditPage, option, '59.9139-10.7522-current.temp');

  // Wait for unit label to appear after timeseries selection
  const unitLabel = editorRow.getByText(/Unit:/i);
  await expect(unitLabel).toBeVisible({ timeout: 10000 });

  const targetUnitField = editorRow.locator('label:has-text("Target unit")');
  await expect(targetUnitField).toBeVisible();

  const targetUnitInput = targetUnitField.locator('..').locator('input').first();
  await targetUnitInput.click();

  const unitOptions = panelEditPage.getByGrafanaSelector(option);
  await expect(unitOptions.first()).toBeVisible({ timeout: 5000 });

  const fahrenheitOption = unitOptions.filter({ hasText: /Fahrenheit|°F/i });
  const kelvinOption = unitOptions.filter({ hasText: /Kelvin|K/i });

  const hasTemperatureUnits = await fahrenheitOption.count() > 0 || await kelvinOption.count() > 0;
  expect(hasTemperatureUnits).toBeTruthy();
});

test('"CogniteTimeSeries" unit conversion not shown for timeseries without units', async ({ selectors, readProvisionedDataSource, gotoDashboardPage, readProvisionedDashboard, page, grafanaVersion }) => {
  const { panelEditPage, editorRow, option } = await setupCogniteTimeSeriesPanel({
    readProvisionedDataSource,
    readProvisionedDashboard,
    gotoDashboardPage,
    selectors,
    page,
    grafanaVersion,
  });

  await searchAndSelectTimeSeries(page, editorRow, panelEditPage, option, '59.9139-10.7522-current.clouds');

  // Wait for the search dropdown to close, confirming the selection was processed
  const dropdownOption = panelEditPage
    .getByGrafanaSelector(option)
    .filter({ hasText: /59\.9139-10\.7522-current\.clouds/i })
    .first();
  await expect(dropdownOption).not.toBeVisible();

  // Target Unit and Unit label should NOT appear for timeseries without units
  const targetUnitField = editorRow.locator('label:has-text("Target unit")');
  await expect(targetUnitField).not.toBeVisible();

  const unitLabel = editorRow.getByText(/Unit:/i);
  await expect(unitLabel).not.toBeVisible();
});

test('"CogniteTimeSeries" multiple queries work', async ({ selectors, readProvisionedDataSource, gotoDashboardPage, readProvisionedDashboard, page, grafanaVersion }) => {
  await page.setViewportSize({ width: 1920, height: 1080 });

  const ds = await readProvisionedDataSource({ fileName: 'datasources.yml' });
  const dashboard = await readProvisionedDashboard({ fileName: 'weather-station.json' });
  const dashboardPage = await gotoDashboardPage(dashboard);

  const searchTerms = ['59.9139-10.7522-current.temp', '59.9139-10.7522-current.pressure', '59.9139-10.7522-current.humidity'];
  const expectedLabels = ['temperature', 'pressure', 'humidity'];

  const panelEditPage = await addPanelHelper(dashboardPage, page, grafanaVersion);
  await panelEditPage.datasource.set(ds.name);

  const addQuery = addQueryButton(page, grafanaVersion, panelEditPage.getByGrafanaSelector(selectors.components.QueryTab.addQuery));
  for (const [index, searchTerm] of searchTerms.entries()) {
    if (index > 0) {
      await addQuery.click();
    }

    const queryLetter = String.fromCharCode(65 + index);
    const editorRow = panelEditPage.getQueryEditorRow(queryLetter);

    // Wait for Time series tab and click it
    const timeSeriesTab = editorRow.getByText('Time series', { exact: true }).first();
    await expect(timeSeriesTab).toBeVisible();
    await timeSeriesTab.click();

    const viewField = editorRow.locator('label:has-text("View")').locator('..');
    const viewDropdown = viewField.locator('input').first();
    await viewDropdown.click();

    const option = selectors.components.Select.option;
    const cogniteTimeSeriesOption = panelEditPage.getByGrafanaSelector(option).filter({ hasText: /CogniteTimeSeries.*cdf_cdm/i });
    await expect(cogniteTimeSeriesOption.first()).toBeVisible({ timeout: 10000 });
    await cogniteTimeSeriesOption.first().click();

    await searchAndSelectTimeSeries(page, editorRow, panelEditPage, option, searchTerm, queryLetter);

    const labelInput = editorRow.locator(`input[id="label-${queryLetter}"]`);
    await labelInput.clear();
    await labelInput.fill(`TST ${expectedLabels[index]}`);
    // The label is applied when the field loses focus.
    await labelInput.blur();
  }

  await waitForQueriesToFinish(page);

  for (const label of expectedLabels) {
    const legendText = panelEditPage.panel.locator.getByText(`TST ${label}`);
    await expect(legendText).toBeVisible({ timeout: 10000 });
  }
});

test('"CogniteTimeSeries with Activities" panel loads with annotations', async ({ gotoDashboardPage, readProvisionedDashboard, page }) => {
  await page.setViewportSize({ width: 1920, height: 1080 });

  const dashboard = await readProvisionedDashboard({ fileName: 'weather-station-core.json' });
  const dashboardPage = await gotoDashboardPage(dashboard);

  const ACTIVITIES_PANEL_ID = '6';
  const panelEditPage = await dashboardPage.gotoPanelEditPage(ACTIVITIES_PANEL_ID);

  await expect(page.getByText('CogniteTimeSeries with Activities - Core Data Model')).toBeVisible();

  await waitForQueriesToFinish(page);

  await expect(panelEditPage.panel.locator).toBeVisible();
});

test('"CogniteTimeSeries" activities toggle appears when timeseries selected', async ({ selectors, readProvisionedDataSource, gotoDashboardPage, readProvisionedDashboard, page, grafanaVersion }) => {
  const { panelEditPage, editorRow, option } = await setupCogniteTimeSeriesPanel({
    readProvisionedDataSource,
    readProvisionedDashboard,
    gotoDashboardPage,
    selectors,
    page,
    grafanaVersion,
  });

  // Activities toggle should NOT be visible yet (no timeseries selected)
  const activitiesToggleBefore = editorRow.locator('#overlay-activities-A');
  await expect(activitiesToggleBefore).not.toBeVisible();

  await searchAndSelectTimeSeries(page, editorRow, panelEditPage, option, '59.9139-10.7522-current.temp');

  // Now the Activities toggle should appear
  const activitiesToggleAfter = editorRow.locator('#overlay-activities-A');
  await expect(activitiesToggleAfter).toBeVisible({ timeout: 5000 });
});

test('"CogniteTimeSeries" enabling activities shows configuration options', async ({ selectors, readProvisionedDataSource, gotoDashboardPage, readProvisionedDashboard, page, grafanaVersion }) => {
  const { panelEditPage, editorRow, option } = await setupCogniteTimeSeriesPanel({
    readProvisionedDataSource,
    readProvisionedDashboard,
    gotoDashboardPage,
    selectors,
    page,
    grafanaVersion,
  });

  await searchAndSelectTimeSeries(page, editorRow, panelEditPage, option, '59.9139-10.7522-current.temp');

  // Enable activities (use JS click to bypass scroll-container viewport restrictions in older Grafana)
  const activitiesToggle = editorRow.locator('#overlay-activities-A');
  await expect(activitiesToggle).toBeVisible({ timeout: 5000 });
  await activitiesToggle.evaluate((el) => (el as HTMLInputElement).click());
  await expect(activitiesToggle).toBeChecked();

  // Wait for activity configuration UI to render
  const activityViewLabel = editorRow.getByText('Activity view', { exact: true });
  await expect(activityViewLabel).toBeVisible({ timeout: 5000 });

  const scheduledToggle = editorRow.getByRole('radio', { name: 'Scheduled' });
  await expect(scheduledToggle).toBeVisible();
});

test('"CogniteTimeSeries" can select activity view', async ({ selectors, readProvisionedDataSource, gotoDashboardPage, readProvisionedDashboard, page, grafanaVersion }) => {
  const { panelEditPage, editorRow, option } = await setupCogniteTimeSeriesPanel({
    readProvisionedDataSource,
    readProvisionedDashboard,
    gotoDashboardPage,
    selectors,
    page,
    grafanaVersion,
  });

  await searchAndSelectTimeSeries(page, editorRow, panelEditPage, option, '59.9139-10.7522-current.temp');

  // Enable activities (use JS click to bypass scroll-container viewport restrictions in older Grafana)
  const activitiesToggle = editorRow.locator('#overlay-activities-A');
  await expect(activitiesToggle).toBeVisible({ timeout: 5000 });
  await activitiesToggle.evaluate((el) => (el as HTMLInputElement).click());
  await page.waitForTimeout(1000);

  // The activity view field appears once the overlay is on.
  const activityViewInput = editorRow.locator('#activity-view-A');
  await expect(activityViewInput).toBeVisible({ timeout: 5000 });
  await activityViewInput.click();

  const activityViewOption = panelEditPage.getByGrafanaSelector(option).filter({ hasText: /CogniteActivity.*cdf_cdm/i });
  await expect(activityViewOption.first()).toBeVisible({ timeout: 10000 });

  await activityViewOption.first().click();

  await expect(activityViewOption.first()).not.toBeVisible();
});

test('"CogniteTimeSeries" scheduled time toggle works', async ({ selectors, readProvisionedDataSource, gotoDashboardPage, readProvisionedDashboard, page, grafanaVersion }) => {
  const { panelEditPage, editorRow, option } = await setupCogniteTimeSeriesPanel({
    readProvisionedDataSource,
    readProvisionedDashboard,
    gotoDashboardPage,
    selectors,
    page,
    grafanaVersion,
  });

  await searchAndSelectTimeSeries(page, editorRow, panelEditPage, option, '59.9139-10.7522-current.temp');

  // Enable activities (use JS click to bypass scroll-container viewport restrictions in older Grafana)
  const activitiesToggle = editorRow.locator('#overlay-activities-A');
  await expect(activitiesToggle).toBeVisible({ timeout: 5000 });
  await activitiesToggle.evaluate((el) => (el as HTMLInputElement).click());
  await page.waitForTimeout(1000);

  const scheduledToggle = editorRow.getByRole('radio', { name: 'Scheduled' });
  await expect(scheduledToggle).toBeVisible({ timeout: 5000 });

  await expect(scheduledToggle).not.toBeChecked();

  await scheduledToggle.click();
  await expect(scheduledToggle).toBeChecked();

  await editorRow.getByRole('radio', { name: 'Actual' }).click();
  await expect(scheduledToggle).not.toBeChecked();
});

test('"GraphQL" query type plots its type and skips the others', async ({ readProvisionedDataSource, page }) => {
  test.setTimeout(90_000);
  const ds = await readProvisionedDataSource({ fileName: 'datasources.yml', name: 'Cognite Data Fusion - Core Only' });
  // Only the fixture spaces, which hold numeric, string and state time series, so the
  // rows do not depend on whatever else the project holds.
  const graphQlQuery = `{
  listCogniteTimeSeries(first: 1000, filter: { space: { in: ["grafana-ts-fixtures", "state-ts-real-data"] } }) {
    items { space externalId name type }
  }
}`;
  const query = {
    refId: 'A',
    datasource: { type: ds.type, uid: ds.uid },
    tab: 'Data Models',
    aggregation: 'none',
    flexibleDataModellingQuery: { externalId: 'CogniteCore', space: 'cdf_cdm', version: 'v1', graphQlQuery, tsKeys: [] },
  };
  const panes = { e2e: { datasource: ds.uid, queries: [query], range: { from: 'now-1y', to: 'now' } } };
  const dataOfType = (type: string) =>
    page.waitForResponse(
      async (response) =>
        response.url().endsWith('/timeseries/data/list') &&
        response.ok() &&
        (await response.json()).items?.[0]?.type === type
    );

  const numeric = dataOfType('numeric');
  await page.goto(`/explore?schemaVersion=1&orgId=1&panes=${encodeURIComponent(JSON.stringify(panes))}`);
  await numeric;

  for (const [label, type] of [['String', 'string'], ['State', 'state']]) {
    const data = dataOfType(type);
    await page.getByRole('radio', { name: label }).click();
    await data;
    await expect(page.getByTestId('warning-message')).toContainText(
      new RegExp(`time series that (is|are) not ${type}`),
      { timeout: 30000 }
    );
  }
});

test('"Activities" tab opens on the active activities with its default sort and columns', async ({ readProvisionedDataSource, readProvisionedDashboard, gotoDashboardPage, page, grafanaVersion }) => {
  await page.setViewportSize({ width: 1920, height: 1080 });
  const ds = await readProvisionedDataSource({ fileName: 'datasources.yml' });
  const dashboard = await readProvisionedDashboard({ fileName: 'weather-station.json' });
  const dashboardPage = await gotoDashboardPage(dashboard);
  const panelEditPage = await addPanelHelper(dashboardPage, page, grafanaVersion);
  await panelEditPage.datasource.set(ds.name);
  const editorRow = panelEditPage.getQueryEditorRow('A');

  const activitiesTab = editorRow.getByText('Activities', { exact: true });
  await expect(activitiesTab).toBeVisible();
  await activitiesTab.click();

  await expect(editorRow.getByRole('radio', { name: 'Active in time range' })).toBeChecked();
  await expect(editorRow.getByRole('radio', { name: 'Assets' })).toBeChecked();
  // The default sort key, which also appears as a column chip.
  await expect(editorRow.getByText('startTime', { exact: true }).first()).toBeVisible();
  await expect(editorRow.locator('#activity-columns-A')).toBeVisible();
  await expect(editorRow.locator('#cognite-activity-instances-A')).toBeVisible();

  // The standard activity view is picked once the views load.
  await expect(editorRow.getByText(/CogniteActivity.*cdf_cdm/i).first()).toBeVisible({ timeout: 10000 });
});
