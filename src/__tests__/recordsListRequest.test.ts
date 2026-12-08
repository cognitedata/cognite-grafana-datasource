import noticeCases from '../../testdata/backend-parity/records-window-notices.json';
import cases from '../../testdata/backend-parity/records-list-requests.json';
import { applyStreamConstraints, buildRecordsFilterRequest, unmappedSortRows } from '../cdf/records/request';
import { defaultRecordsQuery, RecordsQuery, Tuple } from '../types';

describe('Records list request parity', () => {
  it.each(cases)('$name', ({ query, range, body, unmapped }) => {
    const target = query as RecordsQuery;
    expect(buildRecordsFilterRequest(target, range as Tuple<number> | null)).toEqual(body);
    expect(unmappedSortRows(target.sort)).toEqual(unmapped);
  });
});

it.each(noticeCases)('matches custom window notices for $from', ({ from, warnings }) => {
  const query: RecordsQuery = { ...defaultRecordsQuery, timeFilterMode: 'custom', timeFilterFrom: from };
  expect(applyStreamConstraints(query, null, [0, 10000], {}).warnings).toEqual(warnings);
});
