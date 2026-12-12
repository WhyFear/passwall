import {configSaveError} from './ConfigPage';

jest.mock('../api', () => ({configApi: {}}));

test('identifies a rejected webhook without its URL or payload', () => {
  const error = {
    message: 'secret',
    response: {data: {job: 2, webhook: 1, reason: 'blocked', url: 'secret'}},
  };
  expect(configSaveError(error)).toBe('定时任务 #2 的 Webhook #1 保存失败，目标不在允许范围内');
});
