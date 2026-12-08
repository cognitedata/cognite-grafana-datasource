import cases from '../../testdata/backend-parity/records-list-requests.json';
import { buildRecordsFilterRequest, unmappedSortRows } from '../cdf/records/request';
import { RecordsQuery, Tuple } from '../types';

describe('Records list request parity', () => {
  it.each(cases)('$name', ({ query, range, body, unmapped }) => {
    const target = query as RecordsQuery;
    expect(buildRecordsFilterRequest(target, range as Tuple<number> | null)).toEqual(body);
    expect(unmappedSortRows(target.sort)).toEqual(unmapped);
  });
});
