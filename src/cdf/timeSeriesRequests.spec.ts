import { dateTime } from '@grafana/data';
import requests from '../../testdata/backend-parity/time-series-requests.json';
import { QueriesDataItem, QueryOptions, QueryTarget } from '../types';
import { datapointRequestContext, datapointsPath, formQueriesForTargets, resolveTargetFill } from './client';

describe('CDM time-series request parity', () => {
  afterEach(() => jest.restoreAllMocks());

  it.each(requests)('$name', ({ kind, target, body, path, warning, browserZone, range }) => {
    const query = target as QueryTarget;
    const type = query.latestValue ? 'latest' : 'data';
    const input: QueriesDataItem = {
      target: query,
      kind: kind as QueriesDataItem['kind'],
      type,
      items: [{ instanceId: target.cogniteTimeSeries.instanceId }],
    };
    if (browserZone) {
      const resolved = Intl.DateTimeFormat().resolvedOptions();
      jest.spyOn(Intl.DateTimeFormat.prototype, 'resolvedOptions').mockReturnValue({ ...resolved, timeZone: browserZone });
    }
    const options = {
      range: { from: dateTime(range?.[0] ?? 0), to: dateTime(range?.[1] ?? 600000) },
      intervalMs: 60000,
      timezone: browserZone ? 'browser' : target.timeZone,
    } as QueryOptions;

    if (browserZone) {
      expect(datapointRequestContext(options)).toEqual({ timeZone: target.timeZone });
    }
    expect(datapointsPath(type)).toBe(path);
    expect(formQueriesForTargets([input], options)).toEqual([body]);
    expect(resolveTargetFill(query, type, options.intervalMs).warning ?? '').toBe(warning);
  });
});
