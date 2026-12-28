// The runtime-only build supports a same-origin CSP without eval or a build step.
const { createApp, h, ref, onMounted, Transition } = Vue
const { createRouter, createWebHistory, RouterLink, RouterView } = VueRouter

function safeUrl(u) {
  if (typeof u !== 'string' || !u) return '#'
  try {
    const url = new URL(u, location.href)
    return ['http:', 'https:'].includes(url.protocol) ? url.href : '#'
  } catch {
    return '#'
  }
}

function link(to, text, className) {
  return h(RouterLink, { to, class: className }, () => text)
}

// Keep each screen's heading and navigation visible while the API responds.
function load(path, render) {
  const data = ref(null)
  const error = ref('')
  onMounted(async () => {
    try {
      const response = await fetch(path)
      if (!response.ok) throw new Error('API ' + response.status)
      data.value = (await response.json()).data
    } catch (e) {
      error.value = e.message
    }
  })
  return () => {
    if (error.value) return h('p', { class: 'error', role: 'alert' }, error.value)
    if (data.value === null) return h('p', { class: 'loading', role: 'status' }, 'Loading…')
    return render(data.value)
  }
}

function articles(home) {
  return {
    setup() {
      const list = load('/api/articles', rows => rows.map(a =>
        h(RouterLink, { key: a.id, to: '/articles/' + encodeURIComponent(a.id), class: 'card' }, () => [
          h('span', { class: 'tag' }, a.category || 'general'),
          h(home ? 'h3' : 'h2', a.title),
          h('p', { class: 'meta' }, a.summary),
        ])))
      return () => h('div', [
        ...(home ? [
          h('h1', 'Welcome to the SPA Demo'),
          h('p', 'A Vue 3 and Vue Router application backed by a GoFastr JSON API.'),
          h('h2', 'Recent Articles'),
        ] : [link('/', '← Home', 'back'), h('h1', 'Articles')]),
        list(),
      ])
    },
  }
}

const ArticleDetail = {
  props: ['id'],
  setup(props) {
    const detail = load('/api/articles/' + encodeURIComponent(props.id), article => {
      document.title = article.title + ' | GoFastr SPA Demo'
      document.querySelector('meta[name="description"]').content = article.summary || article.title
      return [
        h('span', { class: 'tag' }, article.category || 'general'),
        h('h1', article.title),
        h('p', article.summary),
        h('div', { class: 'detail-body' }, article.body),
      ]
    })
    return () => h('div', [link('/articles', '← Articles', 'back'), detail()])
  },
}

const ProjectList = {
  setup() {
    const projects = load('/api/projects', rows => rows.map(p =>
      h('div', { key: p.id, class: 'card' }, [
        h('h2', p.name),
        h('p', { class: 'meta' }, p.description),
        p.url && h('a', { href: safeUrl(p.url), target: '_blank', rel: 'noopener', class: 'project-link' }, p.url),
      ])))
    return () => h('div', [link('/', '← Home', 'back'), h('h1', 'Projects'), projects()])
  },
}

const About = () => h('div', [
  link('/', '← Home', 'back'),
  h('h1', 'About'),
  h('p', 'GoFastr serves the Vue application and its JSON API from one origin.'),
  h('h2', 'How it works'),
  h('ul', [
    h('li', 'Vue Router uses the History API for direct links to each page.'),
    h('li', 'The Go server serves index.html for client routes and JSON for entity requests.'),
    h('li', 'Vue 3 and Vue Router 4 run locally without a frontend build step.'),
  ]),
  h('h2', 'API endpoints'),
  h('ul', ['/api/articles', '/api/articles/:id', '/api/projects', '/api/site'].map(path =>
    h('li', [h('code', 'GET ' + path)]))),
])

const routes = [
  { path: '/', name: 'Home', component: articles(true), description: 'Read the latest articles in the GoFastr Vue demo.' },
  { path: '/articles', name: 'Articles', component: articles(false), description: 'Browse articles served by the GoFastr API.' },
  { path: '/articles/:id', name: 'Article', component: ArticleDetail, props: true, description: 'Read an article from the GoFastr demo.' },
  { path: '/projects', name: 'Projects', component: ProjectList, description: 'Explore GoFastr projects and tools.' },
  { path: '/about', name: 'About', component: { render: About }, description: 'Learn how GoFastr and Vue Router share one server.' },
]
const router = createRouter({ history: createWebHistory(), routes })
router.afterEach(to => {
  const route = routes.find(r => r.name === to.name)
  if (!route) return
  document.querySelector('link[rel="canonical"]').href = 'https://spa.example' + to.path
  document.querySelector('meta[name="description"]').content = route.description
  document.title = route.name + ' | GoFastr SPA Demo'
})

const app = createApp({
  render() {
    return [
      h('nav', [
        h('span', { class: 'logo' }, 'GoFastr SPA'),
        h('div', { class: 'links' }, routes.filter(r => !r.props).map(r => link(r.path, r.name))),
      ]),
      h('main', { class: 'page' }, [
        h(RouterView, null, {
          default: ({ Component, route }) => h(Transition, { name: 'fade', mode: 'out-in' },
            () => Component && h(Component, { key: route.path })),
        }),
      ]),
      h('footer', 'Built with GoFastr, Vue 3 and Vue Router'),
    ]
  },
})
app.use(router)
app.mount('#app')
