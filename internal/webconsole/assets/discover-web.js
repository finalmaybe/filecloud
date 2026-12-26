import {discover} from './discover.js';
import {fileIcon} from './file-icon.js';

const host = document.querySelector('[data-discover]');
const base = id => `/v1/libraries/${id}`;
const web = lib => `/libraries/${lib.id}`;
async function get(url) {
  const response = await fetch(url, {redirect:'error',headers:{'Filecloud-Directory-Sizes':'deferred'}});
  if (response.status === 401) location.replace('/login');
  if (!response.ok) throw new Error();
  return response.json();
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
  async read(id, commit, path, offset) {
    const q = new URLSearchParams({Path:path,Offset:offset});
    if (commit) q.set('CommitId',commit);
    return (await get(`${base(id)}/files?${q}`)).Directory;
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
  size: async (id,commit) => (await get(`${base(id)}/size?CommitId=${commit}`)).Size,
  manageURL: lib => `${web(lib)}/retention`,
});
