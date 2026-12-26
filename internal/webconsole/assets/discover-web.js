import {discover} from './discover.js';
import {fileIcon} from './file-icon.js';

const host = document.querySelector('[data-discover]');
const base = id => `/v1/libraries/${id}`;
const web = lib => `/libraries/${lib.id}`;
async function get(url, signal, cursor) {
  const response = await fetch(url, {signal, redirect:'error'});
  if (response.status === 401) location.replace('/login');
  if (cursor && [400, 410].includes(response.status)) return {Expired: true};
  if (!response.ok) throw new Error();
  return response.json();
}
function indexPage(endpoint, params, signal) {
  const q = new URLSearchParams();
  for (const [name, value] of Object.entries(params)) {
    if (value) q.set(name, value);
  }
  return get(`/v1/${endpoint}?${q}`, signal, params.PageToken);
}
function visit(file) {
  if (file.Path === '.') return;
  void fetch(`${base(file.library.id)}/marks`, {method:'POST',redirect:'error',keepalive:true,
    headers:{'Content-Type':'application/json'}, body:JSON.stringify({Path:file.Path})}).catch(() => {});
}

discover(host, host.dataset.discover, {
  async libraries() {
    const libs = [];
    let next;
    do {
      const q = new URLSearchParams({PageSize:'500'});
      if (next) q.set('PageToken',next);
      const page = await get(`/v1/libraries?${q}`);
      for (const lib of page.Libraries) libs.push({id:lib.LibraryId,name:lib.Name});
      next = page.NextPageToken;
    } while (next);
    return libs;
  },
  discover: (params, signal) => indexPage('discover', params, signal),
  photos: (LibraryId, Query, PageToken, signal) => indexPage('photos', {LibraryId, Query, PageToken}, signal),
  async trashFiles(id, commit, paths) {
    const response = await fetch(`${base(id)}/trash-files`, {
      method:'POST', redirect:'error', headers:{'Content-Type':'application/json'},
      body:JSON.stringify({CommitId:commit, Paths:paths}),
    });
    if (response.status === 401) location.replace('/login');
    if (response.status === 412) return 'stale';
    if (!response.ok) throw new Error();
    return 'ok';
  },
  thumbnail: file => `${base(file.library.id)}/thumbnail?${new URLSearchParams({CommitId:file.commit,Path:file.Path})}`,
  href(file, folder) {
    const q = new URLSearchParams({path:file.Path});
    if (file.commit) q.set('commit',file.commit);
    return `${web(file.library)}${folder ? '' : '/file-preview'}?${q}`;
  },
  preview:visit, folder:visit,
  icon(file) {
    const icon = document.querySelector('#discover-icon').content.firstElementChild.cloneNode(true);
    icon.querySelector('use').setAttribute('href', '#i-' + (file.Type === 'Directory' ? 'folder' : fileIcon(file.Name)));
    return icon;
  },
  space: id => get(`${base(id)}/space`),
  manageURL: lib => `${web(lib)}/retention`,
});
