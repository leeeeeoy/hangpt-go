import { createAdminPanel } from './admin.js';

const shell = document.querySelector('.shell');
const accountPanel = document.querySelector('#account-panel');
const loginPanel = document.querySelector('#login');
const form = document.querySelector('#login-form');
const loginButton = document.querySelector('#login-button');
const loginStatus = document.querySelector('#login-status');
const username = document.querySelector('#username');
const password = document.querySelector('#password');
const profilePanel = document.querySelector('#profile');
const profileTitle = document.querySelector('#profile-title');
const profileUsername = document.querySelector('#profile-username');
const profileRole = document.querySelector('#profile-role');
const adminButton = document.querySelector('#admin-button');
let sessionTimer;
let adminToken;
const admin = createAdminPanel(() => adminToken, showLogin);

function showStatus(message, isError = false) {
  loginStatus.classList.toggle('is-error', isError);
  loginStatus.textContent = message;
}

function showLogin(message = '') {
  clearTimeout(sessionTimer);
  adminToken = undefined;
  admin.close();
  adminButton.hidden = true;
  shell.classList.remove('is-admin');
  accountPanel.hidden = false;
  profileUsername.textContent = '';
  profileRole.textContent = '';
  profilePanel.hidden = true;
  loginPanel.hidden = false;
  document.title = '로그인 | Hangpt';
  form.reset();
  showStatus(message);
  username.focus();
}

form.addEventListener('submit', async (event) => {
  event.preventDefault();
  if (loginButton.disabled) return;

  loginButton.disabled = true;
  loginButton.textContent = '로그인 중…';
  showStatus('');

  try {
    const response = await fetch('/auth/login', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ username: username.value, password: password.value }),
    });
    if (response.status === 401) {
      password.value = '';
      password.focus();
      showStatus('아이디 또는 비밀번호를 확인해 주세요.', true);
      return;
    }
    if (response.status === 429) {
      showStatus('로그인 요청이 너무 많습니다. 잠시 후 다시 시도해 주세요.', true);
      return;
    }
    if (response.status === 403) {
      showStatus('현재 연결 IP는 접근이 차단되었습니다.', true);
      return;
    }
    if (!response.ok) throw new Error('Login failed');

    const session = await response.json();
    const expiresAt = Date.now() + session.expires_in * 1000;
    const profileResponse = await fetch('/users/me', {
      headers: { Authorization: `Bearer ${session.access_token}` },
    });
    if (!profileResponse.ok) throw new Error('Profile request failed');

    const profile = await profileResponse.json();
    profileUsername.textContent = profile.username;
    profileRole.textContent = profile.role;
    adminButton.hidden = profile.role !== 'ADMIN';
    adminToken = adminButton.hidden ? undefined : session.access_token;
    form.reset();
    loginPanel.hidden = true;
    profilePanel.hidden = false;
    document.title = '내 계정 | Hangpt';
    profileTitle.focus();
    sessionTimer = setTimeout(() => showLogin('로그인 시간이 만료되었습니다. 다시 로그인해 주세요.'), expiresAt - Date.now());
  } catch {
    showStatus('로그인을 완료할 수 없습니다. 잠시 후 다시 시도해 주세요.', true);
  } finally {
    loginButton.disabled = false;
    loginButton.textContent = '로그인';
  }
});

document.querySelector('#logout-button').addEventListener('click', () => showLogin());
document.querySelector('#admin-logout').addEventListener('click', () => showLogin());
adminButton.addEventListener('click', () => {
  accountPanel.hidden = true;
  shell.classList.add('is-admin');
  document.title = '운영 관리 | Hangpt';
  admin.open();
});
document.querySelector('#admin-account').addEventListener('click', () => {
  admin.close();
  shell.classList.remove('is-admin');
  accountPanel.hidden = false;
  document.title = '내 계정 | Hangpt';
  adminButton.focus();
});
loginButton.disabled = false;
