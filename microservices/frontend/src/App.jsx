import React, { useEffect, useMemo, useRef, useState } from 'react';
import { createRoot } from 'react-dom/client';
import ReactMarkdown from 'react-markdown';
import remarkGfm from 'remark-gfm';
import { gsap } from 'gsap';
import { ScrollTrigger } from 'gsap/ScrollTrigger';
import { useGSAP } from '@gsap/react';
import {
  ArrowRight,
  Bot,
  CheckCircle2,
  CircleDot,
  Clock3,
  Database,
  Edit3,
  ExternalLink,
  LayoutDashboard,
  LogOut,
  Plus,
  RefreshCw,
  Search,
  Send,
  ShieldCheck,
  Sparkles,
  UserRound,
  UsersRound,
  Workflow,
  Zap
} from 'lucide-react';
import './styles.css';

gsap.registerPlugin(ScrollTrigger);

const authURL = import.meta.env.VITE_AUTH_URL || 'http://localhost:8081';
const userURL = import.meta.env.VITE_USER_URL || 'http://localhost:8082';
const ticketURL = import.meta.env.VITE_TICKET_URL || 'http://localhost:8083';
const agentURL = import.meta.env.VITE_AGENT_URL || 'http://localhost:8084';

const statuses = [
  ['backlog', 'Backlog'],
  ['to_do', 'To Do'],
  ['in_progress', 'In Progress'],
  ['in_review', 'In Review'],
  ['done', 'Done']
];

const categories = ['INFRA', 'BACKEND', 'FRONTEND', 'AGENT', 'OPS'];

function App() {
  const [token, setToken] = useState(localStorage.getItem('ticketops.token') || '');
  const [user, setUser] = useState(null);
  const [screen, setScreen] = useState(token ? 'board' : 'landing');
  const [tickets, setTickets] = useState([]);
  const [users, setUsers] = useState([]);
  const [selected, setSelected] = useState(null);
  const [query, setQuery] = useState('');
  const [notice, setNotice] = useState('');
  const [busy, setBusy] = useState(false);
  const [authMode, setAuthMode] = useState('login');
  const [agentInput, setAgentInput] = useState('What changed around Terraform drift, and create a follow-up ticket if needed.');
  const [agentMessages, setAgentMessages] = useState([]);
  const [agentTrace, setAgentTrace] = useState([]);
  const [agentSources, setAgentSources] = useState([]);
  const [agentStatus, setAgentStatus] = useState('');
  const [conversations, setConversations] = useState([]);
  const [activeConversation, setActiveConversation] = useState(null);
  const [draggingTicketId, setDraggingTicketId] = useState('');
  const [dragOverStatus, setDragOverStatus] = useState('');
  const landingRef = useRef(null);

  useGSAP(() => {
    gsap.from('.landing-nav, .hero-copy > *, .hero-console', { y: 22, opacity: 0, duration: 0.8, stagger: 0.08, ease: 'power3.out' });
    gsap.from('.bento-card', {
      scrollTrigger: { trigger: '.landing-bento', start: 'top 80%' },
      y: 40,
      opacity: 0,
      duration: 0.7,
      stagger: 0.07,
      ease: 'power3.out'
    });
    gsap.to('.reveal-word', {
      scrollTrigger: { trigger: '.landing-agent', start: 'top 75%', end: 'bottom 65%', scrub: true },
      opacity: 1,
      stagger: 0.12
    });
  }, { scope: landingRef });

  const api = useMemo(() => async (base, path, options = {}) => {
    const response = await fetch(base + path, {
      ...options,
      headers: {
        'Content-Type': 'application/json',
        ...(token ? { Authorization: `Bearer ${token}` } : {}),
        ...(options.headers || {})
      }
    });
    if (!response.ok) throw new Error(await response.text());
    return response.json();
  }, [token]);

  useEffect(() => {
    if (token) refreshData();
  }, [token]);

  const visibleTickets = tickets.filter((ticket) => {
    const text = `${ticketLabel(ticket)} ${ticket.category || ''} ${ticket.title} ${ticket.description}`.toLowerCase();
    return text.includes(query.toLowerCase());
  });

  async function refreshData() {
    if (!token) return;
    try {
      const [me, remoteTickets, remoteUsers] = await Promise.all([
        api(authURL, '/auth/me'),
        api(ticketURL, '/tickets'),
        api(userURL, '/users')
      ]);
      setUser(me);
      setTickets(remoteTickets);
      setUsers(remoteUsers);
      setSelected((current) => remoteTickets.find((ticket) => ticket.id === current?.id) || remoteTickets[0] || null);
      await refreshConversations();
      setNotice('');
    } catch {
      setNotice('Could not refresh the workspace. Check the backend services.');
    }
  }

  async function refreshConversations() {
    if (!token) return;
    try {
      const items = await api(agentURL, '/agent/conversations');
      setConversations(items);
      if (!activeConversation && items.length > 0) {
        await loadConversation(items[0].id);
      }
    } catch {
      setConversations([]);
    }
  }

  async function loadConversation(id) {
    const data = await api(agentURL, `/agent/conversations/${id}`);
    setActiveConversation(data.conversation);
    const loaded = (data.messages || []).map((message) => ({
      role: message.role,
      content: message.content,
      metadata: parseMetadata(message.metadata)
    }));
    setAgentMessages(loaded);
    const lastAssistant = [...loaded].reverse().find((message) => message.role === 'assistant');
    setAgentTrace(lastAssistant?.metadata?.toolCalls || []);
    setAgentSources(lastAssistant?.metadata?.sources || []);
  }

  async function createConversation() {
    const item = await api(agentURL, '/agent/conversations', { method: 'POST', body: JSON.stringify({ title: 'New chat' }) });
    setConversations((items) => [item, ...items]);
    setActiveConversation(item);
    setAgentMessages([]);
    setAgentTrace([]);
    setAgentSources([]);
  }

  async function clearConversation() {
    if (!activeConversation) return;
    await api(agentURL, `/agent/conversations/${activeConversation.id}/messages`, { method: 'DELETE' });
    setAgentMessages([]);
    setAgentTrace([]);
    setAgentSources([]);
    await refreshConversations();
  }

  async function deleteConversation() {
    if (!activeConversation) return;
    await api(agentURL, `/agent/conversations/${activeConversation.id}`, { method: 'DELETE' });
    const remaining = conversations.filter((item) => item.id !== activeConversation.id);
    setConversations(remaining);
    setActiveConversation(null);
    setAgentMessages([]);
    setAgentTrace([]);
    setAgentSources([]);
    if (remaining[0]) await loadConversation(remaining[0].id);
  }

  async function submitAuth(event) {
    event.preventDefault();
    setBusy(true);
    setNotice('');
    const form = new FormData(event.currentTarget);
    const payload = {
      email: form.get('email'),
      password: form.get('password')
    };
    if (authMode === 'register') {
      payload.displayName = form.get('displayName');
    }
    try {
      const route = authMode === 'register' ? '/auth/register' : '/auth/login';
      const result = await api(authURL, route, { method: 'POST', body: JSON.stringify(payload) });
      localStorage.setItem('ticketops.token', result.token);
      setToken(result.token);
      setUser(result.user);
      setScreen('board');
    } catch (error) {
      setNotice(cleanError(error));
    } finally {
      setBusy(false);
    }
  }

  async function createTicket(event) {
    event.preventDefault();
    const form = new FormData(event.currentTarget);
    const targetStatus = form.get('status') || 'backlog';
    const body = {
      category: form.get('category'),
      title: form.get('title'),
      description: form.get('description'),
      priority: form.get('priority'),
      effort: Number(form.get('effort')),
      assigneeId: form.get('assigneeId')
    };
    try {
      let created = await api(ticketURL, '/tickets', { method: 'POST', body: JSON.stringify(body) });
      if (targetStatus !== 'backlog') {
        created = await api(ticketURL, `/tickets/${created.id}/transition`, { method: 'POST', body: JSON.stringify({ status: targetStatus }) });
      }
      setTickets((items) => [created, ...items]);
      setSelected(created);
      event.currentTarget.reset();
    } catch (error) {
      setNotice(cleanError(error));
    }
  }

  async function updateTicket(ticket, changes) {
    const previous = tickets;
    const nextStatus = changes.status || ticket.status;
    const patch = {
      title: changes.title,
      description: changes.description,
      priority: changes.priority,
      effort: Number(changes.effort),
      assigneeId: changes.assigneeId
    };
    const optimistic = { ...ticket, ...patch, status: nextStatus };
    setTickets((items) => items.map((item) => item.id === ticket.id ? optimistic : item));
    setSelected(optimistic);
    setNotice('');
    try {
      let updated = await api(ticketURL, `/tickets/${ticket.id}`, { method: 'PATCH', body: JSON.stringify(patch) });
      if (nextStatus !== ticket.status) {
        updated = await api(ticketURL, `/tickets/${ticket.id}/transition`, { method: 'POST', body: JSON.stringify({ status: nextStatus }) });
      }
      setTickets((items) => items.map((item) => item.id === ticket.id ? updated : item));
      setSelected(updated);
      setNotice(`${ticketLabel(updated)} updated.`);
      return true;
    } catch (error) {
      setTickets(previous);
      setSelected(ticket);
      setNotice(cleanError(error));
      return false;
    }
  }

  async function moveTicket(ticket, status) {
    if (!ticket || ticket.status === status) return;
    const previous = tickets;
    const optimistic = { ...ticket, status };
    setTickets((items) => items.map((item) => item.id === ticket.id ? optimistic : item));
    if (selected?.id === ticket.id) setSelected(optimistic);
    try {
      const updated = await api(ticketURL, `/tickets/${ticket.id}/transition`, { method: 'POST', body: JSON.stringify({ status }) });
      setTickets((items) => items.map((item) => item.id === ticket.id ? updated : item));
      if (selected?.id === ticket.id) setSelected(updated);
      setNotice(`${ticketLabel(updated)} moved to ${statusLabel(status)}.`);
    } catch (error) {
      setTickets(previous);
      setNotice(cleanError(error));
    }
  }

  async function askAgent(event) {
    event.preventDefault();
    const text = agentInput.trim();
    if (!text) return;
    let conversation = activeConversation;
    if (!conversation) {
      conversation = await api(agentURL, '/agent/conversations', { method: 'POST', body: JSON.stringify({ title: text.slice(0, 80) || 'New chat' }) });
      setActiveConversation(conversation);
      setConversations((items) => [conversation, ...items]);
    }
    const nextMessages = [...agentMessages, { role: 'user', content: text }];
    setAgentMessages([...nextMessages, { role: 'assistant', content: '' }]);
    setAgentTrace([]);
    setAgentSources([]);
    setAgentStatus('Starting agent run');
    setAgentInput('');
    setBusy(true);
    try {
      await streamAgent({
        token,
        conversationId: conversation.id,
        payload: { question: text, limit: 5 },
        onStatus: setAgentStatus,
        onToolStart: (tool) => setAgentTrace((items) => [...items, tool]),
        onToolDone: (tool) => setAgentTrace((items) => mergeToolTrace(items, tool)),
        onDelta: (delta) => {
          setAgentStatus('Writing response');
          setAgentMessages((messages) => updateLastAssistant(messages, delta));
        },
        onDone: async (result) => {
          setAgentSources(result.sources || []);
          if (result.toolCalls?.length) setAgentTrace(result.toolCalls);
          if (result.results?.[0]?.ticket) setSelected(result.results[0].ticket);
          await refreshData();
          await loadConversation(conversation.id);
        }
      });
    } catch (error) {
      setAgentMessages((messages) => updateLastAssistant(messages, cleanError(error)));
    } finally {
      setAgentStatus('');
      setBusy(false);
    }
  }

  function logout() {
    localStorage.removeItem('ticketops.token');
    setToken('');
    setUser(null);
    setTickets([]);
    setUsers([]);
    setConversations([]);
    setActiveConversation(null);
    setAgentMessages([]);
    setScreen('landing');
  }

  async function streamAgent({ token, conversationId, payload, onStatus, onToolStart, onToolDone, onDelta, onDone }) {
    const streamPath = conversationId ? `/agent/conversations/${conversationId}/stream` : '/agent/stream';
    const response = await fetch(agentURL + streamPath, {
      method: 'POST',
      headers: {
        'Content-Type': 'application/json',
        Authorization: `Bearer ${token}`
      },
      body: JSON.stringify(payload)
    });
    if (!response.ok || !response.body) {
      throw new Error(await response.text());
    }
    const reader = response.body.getReader();
    const decoder = new TextDecoder();
    let buffer = '';
    for (;;) {
      const { value, done } = await reader.read();
      if (done) break;
      buffer += decoder.decode(value, { stream: true });
      const blocks = buffer.split('\n\n');
      buffer = blocks.pop() || '';
      for (const block of blocks) {
        const event = parseSSEBlock(block);
        if (!event) continue;
        if (event.type === 'status') onStatus(event.data.message || 'Working');
        if (event.type === 'tool_start') onToolStart(event.data);
        if (event.type === 'tool_done') onToolDone(event.data);
        if (event.type === 'answer_delta') onDelta(event.data.text || '');
        if (event.type === 'done') await onDone(event.data);
        if (event.type === 'error') throw new Error(event.data.message || 'Agent stream failed');
      }
    }
  }

  function parseSSEBlock(block) {
    const lines = block.split('\n');
    const type = lines.find((line) => line.startsWith('event: '))?.slice(7).trim();
    const dataText = lines.filter((line) => line.startsWith('data: ')).map((line) => line.slice(6)).join('\n');
    if (!type || !dataText) return null;
    try {
      return { type, data: JSON.parse(dataText) };
    } catch {
      return null;
    }
  }

  function updateLastAssistant(messages, delta) {
    const copy = [...messages];
    for (let index = copy.length - 1; index >= 0; index -= 1) {
      if (copy[index].role === 'assistant') {
        copy[index] = { ...copy[index], content: (copy[index].content || '') + delta };
        return copy;
      }
    }
    return [...copy, { role: 'assistant', content: delta }];
  }

  function mergeToolTrace(items, tool) {
    const copy = [...items];
    const index = copy.findLastIndex((item) => item.name === tool.name && item.status === 'running');
    if (index >= 0) {
      copy[index] = tool;
      return copy;
    }
    return [...copy, tool];
  }

  if (!token) {
    return screen === 'auth'
      ? <AuthScreen mode={authMode} setMode={setAuthMode} onSubmit={submitAuth} busy={busy} notice={notice} goLanding={() => setScreen('landing')} />
      : <Landing goAuth={(mode) => { setAuthMode(mode); setScreen('auth'); }} landingRef={landingRef} />;
  }

  return (
    <main className="app-shell">
      <aside className="sidebar">
        <div className="brand"><CircleDot size={20} /> TicketOps</div>
        <nav>
          <button className={screen === 'board' ? 'active' : ''} onClick={() => setScreen('board')}><LayoutDashboard size={17} /> Board</button>
          <button className={screen === 'agent' ? 'active' : ''} onClick={() => setScreen('agent')}><Bot size={17} /> Agent</button>
          <button className={screen === 'team' ? 'active' : ''} onClick={() => setScreen('team')}><UsersRound size={17} /> Team</button>
        </nav>
        <div className="session-card">
          <span>Session</span>
          <strong>{user?.displayName || 'Signed in'}</strong>
          <small>{user?.email}</small>
          <button className="logout-button" onClick={logout}><LogOut size={15} /> Sign out</button>
        </div>
      </aside>

      <section className="main-panel">
        <header className="app-header">
          <div>
            <h1>{screenTitle(screen)}</h1>
            <p>{workspaceSummary(tickets)}</p>
          </div>
          <div className="header-actions">
            {notice ? <span className="notice">{notice}</span> : null}
            <button className="icon-button" onClick={refreshData} title="Refresh workspace"><RefreshCw size={17} /></button>
          </div>
        </header>

        {screen === 'board' ? <BoardScreen tickets={visibleTickets} users={users} selected={selected} setSelected={setSelected} query={query} setQuery={setQuery} moveTicket={moveTicket} updateTicket={updateTicket} createTicket={createTicket} draggingTicketId={draggingTicketId} setDraggingTicketId={setDraggingTicketId} dragOverStatus={dragOverStatus} setDragOverStatus={setDragOverStatus} /> : null}
        {screen === 'agent' ? <AgentScreen messages={agentMessages} input={agentInput} setInput={setAgentInput} askAgent={askAgent} busy={busy} trace={agentTrace} sources={agentSources} selected={selected} users={users} status={agentStatus} conversations={conversations} activeConversation={activeConversation} loadConversation={loadConversation} createConversation={createConversation} clearConversation={clearConversation} deleteConversation={deleteConversation} updateTicket={updateTicket} /> : null}
        {screen === 'team' ? <TeamScreen users={users} tickets={tickets} /> : null}
      </section>
    </main>
  );
}

function Landing({ goAuth, landingRef }) {
  return (
    <main className="landing" ref={landingRef}>
      <nav className="landing-nav">
        <div className="brand"><CircleDot size={20} /> TicketOps</div>
        <div>
          <button onClick={() => goAuth('login')}>Login</button>
          <button className="nav-primary" onClick={() => goAuth('register')}>Register</button>
        </div>
      </nav>
      <section className="landing-hero">
        <div className="hero-copy">
          <h1>Operate tickets with an agent that can act.</h1>
          <p>TicketOps combines workflow management, permission-aware retrieval, grounded web research, and MCP-backed actions in one local microservice platform.</p>
          <div className="hero-actions">
            <button className="primary-button" onClick={() => goAuth('register')}>Create workspace <ArrowRight size={17} /></button>
            <button className="secondary-button" onClick={() => goAuth('login')}>Login</button>
          </div>
        </div>
        <div className="hero-console">
          <div><Bot size={18} /> Agent run</div>
          <p>Find tickets about Terraform drift, verify current provider guidance online, then create a follow-up in INFRA.</p>
          <ul>
            <li><CheckCircle2 size={15} /> RAG searched indexed tickets</li>
            <li><CheckCircle2 size={15} /> Gemini 2.5 Flash researched web sources</li>
            <li><CheckCircle2 size={15} /> MCP created INFRA-104</li>
          </ul>
        </div>
      </section>
      <section className="landing-bento">
        <article className="bento-card wide"><Database size={24} /><h2>PostgreSQL truth, Redis speed</h2><p>Mutable state stays authoritative while cache keys stay scoped to team, filters and permissions.</p></article>
        <article className="bento-card"><Workflow size={24} /><h2>MCP actions</h2><p>Create, update, assign and transition tickets through the same permission boundary as the UI.</p></article>
        <article className="bento-card"><ShieldCheck size={24} /><h2>Permission-aware</h2><p>The agent forwards the user's token and never bypasses backend authorization.</p></article>
        <article className="bento-card"><Sparkles size={24} /><h2>Ticket RAG</h2><p>Qdrant indexes ticket context for semantic recall.</p></article>
        <article className="bento-card"><Zap size={24} /><h2>2.5 Flash</h2><p>Tool-using chat, web research and action synthesis.</p></article>
        <article className="bento-card"><ExternalLink size={24} /><h2>Citations</h2><p>Grounded internet answers can surface source links in the UI.</p></article>
      </section>
      <section className="landing-agent">
        <h2>{'Ask, investigate, decide, and execute from the same conversation.'.split(' ').map((word) => <span className="reveal-word" key={word}>{word} </span>)}</h2>
      </section>
      <footer className="landing-footer">
        <strong>Ready for real workflow automation?</strong>
        <button className="primary-button" onClick={() => goAuth('register')}>Start now</button>
      </footer>
    </main>
  );
}

function AuthScreen({ mode, setMode, onSubmit, busy, notice, goLanding }) {
  return (
    <main className="auth-page">
      <button className="back-button" onClick={goLanding}>Back</button>
      <form className="auth-card" onSubmit={onSubmit}>
        <div className="brand"><CircleDot size={20} /> TicketOps</div>
        <h1>{mode === 'register' ? 'Create your workspace' : 'Welcome back'}</h1>
        {mode === 'register' ? <input name="displayName" placeholder="Display name" required /> : null}
        <input name="email" type="email" placeholder="Email" required />
        <input name="password" type="password" placeholder="Password" required />
        {notice ? <p className="form-error">{notice}</p> : null}
        <button className="primary-button" disabled={busy}>{mode === 'register' ? 'Register' : 'Login'}</button>
        <button type="button" className="text-button" onClick={() => setMode(mode === 'register' ? 'login' : 'register')}>{mode === 'register' ? 'Already have an account?' : 'Need an account?'}</button>
      </form>
    </main>
  );
}

function BoardScreen({ tickets, users, selected, setSelected, query, setQuery, moveTicket, updateTicket, createTicket, draggingTicketId, setDraggingTicketId, dragOverStatus, setDragOverStatus }) {
  function handleDrop(event, status) {
    event.preventDefault();
    const id = event.dataTransfer.getData('text/plain') || draggingTicketId;
    const ticket = tickets.find((item) => item.id === id);
    setDragOverStatus('');
    setDraggingTicketId('');
    if (ticket) moveTicket(ticket, status);
  }

  return (
    <>
      <section className="control-row">
        <label className="search-box"><Search size={17} /><input value={query} onChange={(event) => setQuery(event.target.value)} placeholder="Search ticket id, title, description" /></label>
        <div className="team-avatars">{users.map((member) => <span key={member.id}><UserRound size={15} /> {initials(member.displayName)}</span>)}</div>
      </section>
      <section className="workspace-grid">
        <div className="board">
          {statuses.map(([status, label]) => (
            <section
              className={`lane ${dragOverStatus === status ? 'drag-over' : ''}`}
              key={status}
              onDragEnter={(event) => { event.preventDefault(); setDragOverStatus(status); }}
              onDragOver={(event) => { event.preventDefault(); event.dataTransfer.dropEffect = 'move'; setDragOverStatus(status); }}
              onDragLeave={(event) => { if (event.currentTarget === event.target) setDragOverStatus(''); }}
              onDrop={(event) => handleDrop(event, status)}
            >
              <header><span>{label}</span><strong>{tickets.filter((ticket) => ticket.status === status).length}</strong></header>
              <div className="ticket-list">
                {tickets.filter((ticket) => ticket.status === status).map((ticket) => (
                  <article
                    className={`ticket-card ${selected?.id === ticket.id ? 'selected' : ''} ${draggingTicketId === ticket.id ? 'dragging' : ''}`}
                    key={ticket.id}
                    draggable
                    onClick={() => setSelected(ticket)}
                    onDragStart={(event) => {
                      setDraggingTicketId(ticket.id);
                      event.dataTransfer.effectAllowed = 'move';
                      event.dataTransfer.setData('text/plain', ticket.id);
                    }}
                    onDragEnd={() => {
                      setDraggingTicketId('');
                      setDragOverStatus('');
                    }}
                  >
                    <div className="ticket-card-top"><strong>{ticketLabel(ticket)}</strong><span className={`priority ${ticket.priority}`}>{ticket.priority}</span></div>
                    <h3>{ticket.title}</h3>
                    <p>{ticket.description}</p>
                    <div className="ticket-meta">
                      <span><Clock3 size={14} /> {ticket.effort} pts</span>
                      <span><UserRound size={14} /> {memberName(users, ticket.assigneeId)}</span>
                      <select value={ticket.status} onChange={(event) => moveTicket(ticket, event.target.value)} onClick={(event) => event.stopPropagation()}>
                        {statuses.map(([value, text]) => <option key={value} value={value}>{text}</option>)}
                      </select>
                    </div>
                  </article>
                ))}
              </div>
            </section>
          ))}
        </div>
        <aside className="right-rail"><TicketDetail ticket={selected} users={users} updateTicket={updateTicket} /><CreateTicketForm users={users} createTicket={createTicket} /></aside>
      </section>
    </>
  );
}

function TicketDetail({ ticket, users = [], updateTicket }) {
  const [editing, setEditing] = useState(false);
  const [form, setForm] = useState(() => ticketToForm(ticket));

  useEffect(() => {
    setForm(ticketToForm(ticket));
    setEditing(false);
  }, [ticket?.id]);

  if (!ticket) return <section className="panel"><h2>Ticket Detail</h2><p>Select a ticket.</p></section>;

  function setField(name, value) {
    setForm((current) => ({ ...current, [name]: value }));
  }

  async function submitEdit(event) {
    event.preventDefault();
    if (!updateTicket) return;
    const ok = await updateTicket(ticket, form);
    if (ok) setEditing(false);
  }

  return (
    <section className="panel detail-panel">
      <div className="detail-heading">
        <h2>Ticket Detail</h2>
        {updateTicket ? <button className="icon-button" type="button" title={editing ? 'Close editor' : 'Edit ticket'} onClick={() => setEditing((value) => !value)}><Edit3 size={16} /></button> : null}
      </div>
      <div className="ticket-id-row"><strong>{ticketLabel(ticket)}</strong><span>{(ticket.category || ticketLabel(ticket).split('-')[0]).toLowerCase()}</span></div>
      {editing ? (
        <form className="edit-form" onSubmit={submitEdit}>
          <label>Title<input value={form.title} onChange={(event) => setField('title', event.target.value)} required /></label>
          <label>Description<textarea value={form.description} rows="5" onChange={(event) => setField('description', event.target.value)} /></label>
          <div className="form-row">
            <label>Priority<select value={form.priority} onChange={(event) => setField('priority', event.target.value)}>{['low', 'medium', 'high', 'urgent'].map((value) => <option key={value} value={value}>{value}</option>)}</select></label>
            <label>Effort<input value={form.effort} type="number" min="1" onChange={(event) => setField('effort', event.target.value)} /></label>
          </div>
          <div className="form-row">
            <label>Status<select value={form.status} onChange={(event) => setField('status', event.target.value)}>{statuses.map(([value, text]) => <option key={value} value={value}>{text}</option>)}</select></label>
            <label>Assignee<select value={form.assigneeId} onChange={(event) => setField('assigneeId', event.target.value)}><option value="">Unassigned</option>{users.map((member) => <option key={member.id} value={member.id}>{member.displayName}</option>)}</select></label>
          </div>
          <div className="button-row">
            <button className="primary-button" type="submit">Save changes</button>
            <button className="secondary-button" type="button" onClick={() => { setForm(ticketToForm(ticket)); setEditing(false); }}>Cancel</button>
          </div>
        </form>
      ) : (
        <>
          <h3>{ticket.title}</h3>
          <p>{ticket.description || 'No description.'}</p>
          <div className="metrics">
            <span>{statusLabel(ticket.status)}</span>
            <span>{ticket.priority} priority</span>
            <span>{ticket.effort} effort</span>
          </div>
          <dl className="detail-list">
            <div><dt>Assignee</dt><dd>{memberName(users, ticket.assigneeId)}</dd></div>
            <div><dt>Created</dt><dd>{formatDate(ticket.createdAt)}</dd></div>
            <div><dt>Updated</dt><dd>{formatDate(ticket.updatedAt)}</dd></div>
          </dl>
        </>
      )}
    </section>
  );
}

function CreateTicketForm({ users, createTicket }) {
  return <form className="panel create-form" onSubmit={createTicket}><h2>Create Ticket</h2><select name="category" defaultValue="BACKEND">{categories.map((category) => <option key={category} value={category}>{category}</option>)}</select><input name="title" placeholder="Title" required /><textarea name="description" placeholder="Description" rows="4" /><div className="form-row"><select name="priority" defaultValue="medium"><option value="low">Low</option><option value="medium">Medium</option><option value="high">High</option><option value="urgent">Urgent</option></select><input name="effort" type="number" min="1" defaultValue="3" /></div><div className="form-row"><select name="status" defaultValue="backlog">{statuses.map(([value, text]) => <option key={value} value={value}>{text}</option>)}</select><select name="assigneeId" defaultValue=""><option value="">Unassigned</option>{users.map((member) => <option key={member.id} value={member.id}>{member.displayName}</option>)}</select></div><button className="primary-button"><Plus size={16} /> Add ticket</button></form>;
}

function AgentScreen({ messages, input, setInput, askAgent, busy, trace, sources, selected, users, status, conversations, activeConversation, loadConversation, createConversation, clearConversation, deleteConversation, updateTicket }) {
  return <section className="agent-layout"><aside className="chat-list panel"><div className="chat-list-head"><h2>Chats</h2><button className="primary-button" onClick={createConversation}>New</button></div><div className="chat-list-items">{conversations.length === 0 ? <p>No chats yet.</p> : conversations.map((conversation) => <button key={conversation.id} className={activeConversation?.id === conversation.id ? 'active' : ''} onClick={() => loadConversation(conversation.id)}>{conversation.title}</button>)}</div><div className="chat-actions"><button onClick={clearConversation} disabled={!activeConversation || busy}>Clear</button><button onClick={deleteConversation} disabled={!activeConversation || busy}>Delete</button></div></aside><div className="chat-panel panel"><h2><Bot size={18} /> {activeConversation?.title || 'Agent Chat'}</h2><div className="messages">{messages.length === 0 ? <p className="empty-state">Ask about tickets, request web research, or tell the agent to create/update work.</p> : null}{messages.map((message, index) => <article className={`message ${message.role}`} key={index}>{message.content ? <MarkdownMessage content={message.content} /> : <TypingIndicator label={status || 'Thinking'} />}</article>)}</div>{busy ? <div className="agent-progress"><span className="pulse-dot" /> {status || 'Working'}</div> : null}<form className="agent-input" onSubmit={askAgent}><textarea value={input} onChange={(event) => setInput(event.target.value)} rows="4" placeholder="Ask the agent to investigate, explain, or act..." /><button className="primary-button" disabled={busy}><Send size={16} /> Send</button></form></div><aside className="right-rail"><TicketDetail ticket={selected} users={users} updateTicket={updateTicket} /><section className="panel"><h2>Tool Trace</h2><div className="trace-list">{trace.length === 0 ? <p>No tools used yet.</p> : trace.map((item, index) => <span key={index} className={item.status}>{item.status === 'running' ? 'Running ' : ''}{item.name}</span>)}</div></section><section className="panel"><h2>Sources</h2><div className="sources-list">{sources.length === 0 ? <p>No web citations yet.</p> : sources.map((source) => <a key={source.url || source.URL} href={source.url || source.URL} target="_blank" rel="noreferrer">{source.title || source.Title || source.url || source.URL}</a>)}</div></section></aside></section>;
}

function MarkdownMessage({ content }) {
  return <ReactMarkdown remarkPlugins={[remarkGfm]}>{content}</ReactMarkdown>;
}

function TypingIndicator({ label }) {
  return <span className="typing-indicator"><span /> <span /> <span /> {label}</span>;
}

function TeamScreen({ users, tickets }) {
  return <section className="team-grid">{users.map((member) => { const assigned = tickets.filter((ticket) => ticket.assigneeId === member.id); return <article className="panel team-card" key={member.id}><UserRound size={22} /><h2>{member.displayName}</h2><p>{member.email}</p><strong>{member.role}</strong><span>{assigned.length} assigned tickets</span></article>; })}</section>;
}

function ticketToForm(ticket) {
  return {
    title: ticket?.title || '',
    description: ticket?.description || '',
    priority: ticket?.priority || 'medium',
    effort: String(ticket?.effort || 1),
    status: ticket?.status || 'backlog',
    assigneeId: ticket?.assigneeId || ''
  };
}

function ticketLabel(ticket) {
  return ticket?.ticketKey || ticket?.id || '';
}

function statusLabel(status) {
  return statuses.find(([value]) => value === status)?.[1] || status?.replaceAll('_', ' ') || '';
}

function memberName(users, id) {
  return users.find((member) => member.id === id)?.displayName || 'Unassigned';
}

function formatDate(value) {
  if (!value) return 'Unknown';
  return new Intl.DateTimeFormat(undefined, { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' }).format(new Date(value));
}

function initials(name = '') {
  return name.split(' ').filter(Boolean).slice(0, 2).map((part) => part[0]).join('').toUpperCase() || 'U';
}

function screenTitle(screen) {
  return { board: 'Ticket Board', agent: 'Agent Workspace', team: 'Team' }[screen] || 'TicketOps';
}

function workspaceSummary(tickets) {
  const done = tickets.filter((ticket) => ticket.status === 'done').length;
  return `${tickets.length} tickets, ${done} done, ${tickets.length - done} active`;
}

function cleanError(error) {
  const raw = String(error?.message || error).replace(/^Error:\s*/, '');
  try {
    const parsed = JSON.parse(raw);
    if (parsed.error) return friendlyError(parsed.error);
  } catch {}
  return friendlyError(raw);
}

function friendlyError(message) {
  if (message.includes('unknown field "displayName"')) return 'Login only needs email and password.';
  if (message.includes('unknown field "metadata"')) return 'This chat had stale saved message data. Send the message again and it should continue normally.';
  if (message.includes('invalid credentials')) return 'Invalid email or password.';
  if (message.includes('user already exists')) return 'That email is already registered. Try logging in.';
  if (message.includes('unauthorized')) return 'Your session expired. Please log in again.';
  if (message.includes('Failed to fetch')) return 'The backend is not reachable right now.';
  return message || 'Something went wrong.';
}

function parseMetadata(value) {
  if (!value) return {};
  if (typeof value === 'object') return value;
  try {
    return JSON.parse(value);
  } catch {
    return {};
  }
}

createRoot(document.getElementById('root')).render(<App />);
