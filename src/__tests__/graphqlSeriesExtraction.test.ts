import extractionCases from '../../testdata/backend-parity/graphql-series-extraction.json';
import { FlexibleDataModellingDatasource } from '../datasources/FlexibleDataModellingDatasource';
import { FlexibleDataModellingQuery } from '../types';

describe('GraphQL series extraction parity', () => {
  it.each(extractionCases)('$name', ({ rows, root, fields, tsKeys, label, expected }) => {
    const ds = new FlexibleDataModellingDatasource(undefined!, undefined!);
    const query = { schemaTsKeys: root ? ['_root', ...fields] : fields, tsKeys, label } as FlexibleDataModellingQuery;
    const result = ds['extractTimeseriesItems'](rows, query).map((item) => ({
      ...(item.type === 'target' ? { externalId: item.value } : { instance: item.value }),
      ...(item.kind && { kind: item.kind }),
      ...(item.stateSet !== undefined && { stateSetSelected: true }),
      ...(item.stateSet && { stateSet: item.stateSet }),
      label: item.label,
    }));
    expect(result).toEqual(expected);
  });
});
