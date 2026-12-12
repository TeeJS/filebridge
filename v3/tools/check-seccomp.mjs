import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { readFile } from 'node:fs/promises';

const baselineText = (await readFile(new URL('../deploy/seccomp/docker-29.8.2-default.json', import.meta.url), 'utf8')).replace(/\r\n/g, '\n');
assert.equal(createHash('sha256').update(baselineText).digest('hex'), '536529b665dd0972c37bfb569f5d4ac8a53592e7b00752bc39ff063ca9864c74', 'Docker 29.8.2 baseline changed');
const baseline = JSON.parse(baselineText);
const profileText = (await readFile(new URL('../deploy/seccomp/docker-29.8.2-chromium.json', import.meta.url), 'utf8')).replace(/\r\n/g, '\n');
const profile = JSON.parse(profileText);
const namespaceRule = {
  comment: 'Allow Chromium user namespace creation',
  names: ['clone', 'setns', 'unshare'],
  action: 'SCMP_ACT_ALLOW',
  args: [],
  includes: {},
  excludes: {},
};
assert.deepEqual(profile, { ...baseline, syscalls: [...baseline.syscalls, namespaceRule] }, 'Only the documented namespace rule may differ');
assert.equal(profile.defaultAction, 'SCMP_ACT_ERRNO');
assert.equal(profile.defaultErrnoRet, 1);
console.log(`Docker 29.8.2 seccomp baseline verified; only clone/setns/unshare added; clone3 unchanged. Profile SHA256 ${createHash('sha256').update(profileText).digest('hex')}`);
