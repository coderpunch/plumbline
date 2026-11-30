import { getOptions } from '/usr/local/renovate/dist/config/options/index.js';
const out = getOptions().map(o => {
  const r = { name: o.name, type: o.type };
  if (o.subType) r.subType = o.subType;
  if (o.globalOnly) r.globalOnly = true;
  if (o.allowedValues) r.allowedValues = o.allowedValues;
  if (o.parents) r.parents = o.parents;
  if (o.experimental) r.experimental = true;
  if (o.inheritConfigSupport) r.inheritConfigSupport = true;
  return r;
}).sort((a, b) => a.name < b.name ? -1 : a.name > b.name ? 1 : 0);
console.log(JSON.stringify(out, null, 1));
