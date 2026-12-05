import {t} from './i18n.js';

// Each marker owns one continuation. Detaching a tab or closing an inspector
// stops observation; reconnecting a cached tab resumes where it left off.
class PageEnd extends HTMLElement {
  connectedCallback() {
    if (!this.started) observer.observe(this.firstElementChild);
  }
  disconnectedCallback() {
    observer.unobserve(this.firstElementChild);
  }
}
const observer = new IntersectionObserver(entries => {
  for (const {target, isIntersecting} of entries) {
    if (isIntersecting && target.isConnected) target.parentElement.run();
  }
});
customElements.define('list-page-end', PageEnd);

export function pageEnd(load, describe = err => err.message || t('未能读取下一批，请重试。')) {
  const end = document.createElement('list-page-end');
  const trigger = document.createElement('span');
  trigger.className = 'page-end-trigger';
  const status = document.createElement('span');
  status.setAttribute('role', 'status');
  end.append(trigger, status);
  end.run = async () => {
    if (end.started) return;
    end.started = true;
    observer.unobserve(trigger);
    status.textContent = t('正在读取…');
    try {
      await load();
      end.remove();
    } catch (err) {
      const retry = document.createElement('button');
      retry.type = 'button';
      retry.textContent = t('重试');
      retry.onclick = () => { end.started = false; end.run(); };
      status.replaceChildren(describe(err), ' ', retry);
    }
  };
  return end;
}
