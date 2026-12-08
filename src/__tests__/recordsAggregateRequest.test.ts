import cases from '../../testdata/backend-parity/records-aggregate-requests.json';
import { buildRecordsAggregateRequest } from '../cdf/records/aggregate';
import { RecordsQuery, Tuple } from '../types';

describe('Records aggregate request parity', () => {
  it.each(cases)('$name', ({ query, range, points, body, warnings }) => {
    expect(buildRecordsAggregateRequest(query as RecordsQuery, range as Tuple<number>, { maxDataPoints: points })).toEqual({
      request: body,
      warnings,
    });
  });
});
