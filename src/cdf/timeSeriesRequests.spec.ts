import { dateTime } from '@grafana/data';
import requests from '../../testdata/backend-parity/time-series-requests.json';
import { QueriesDataItem, QueryOptions, QueryTarget } from '../types';
import { datapointsPath, formQueriesForTargets, resolveTargetFill } from './client';

describe('CDM time-series request parity', () => {
  it.each(requests)('$name', ({ kind, target, body, path, warning }) => {
    const query = target as QueryTarget;
    const type = query.latestValue ? 'latest' : 'data';
    const input: QueriesDataItem = {
      target: query,
      kind: kind as QueriesDataItem['kind'],
      type,
      items: [{ instanceId: target.cogniteTimeSeries.instanceId }],
    };
    const options = {
      range: { from: dateTime(0), to: dateTime(600000) },
      intervalMs: 60000,
      timezone: 'timeZone' in target ? target.timeZone : undefined,
    } as QueryOptions;

    expect(datapointsPath(type)).toBe(path);
    expect(formQueriesForTargets([input], options)).toEqual([body]);
    expect(resolveTargetFill(query, type, options.intervalMs).warning ?? '').toBe(warning);
  });
});
