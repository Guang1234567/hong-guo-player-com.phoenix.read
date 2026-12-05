import { createRouter, createWebHistory } from 'vue-router'
import HomeView from '@/views/HomeView.vue'
import RankView from '@/views/RankView.vue'
import FilterView from '@/views/FilterView.vue'
import NewReleasesView from '@/views/NewReleasesView.vue'
import SearchView from '@/views/SearchView.vue'
import WatchView from '@/views/WatchView.vue'
import PersonView from '@/views/PersonView.vue'
import LibraryView from '@/views/LibraryView.vue'

export const router = createRouter({
  history: createWebHistory(),
  scrollBehavior(to, _from, savedPosition) {
    if (savedPosition) return savedPosition
    if (to.hash) return { el: to.hash }
    return { top: 0 }
  },
  routes: [
    { path: '/', name: 'home', component: HomeView },
    { path: '/rank', name: 'rank', component: RankView },
    { path: '/filter', name: 'filter', component: FilterView },
    { path: '/new', name: 'new', component: NewReleasesView },
    { path: '/search', name: 'search', component: SearchView },
    { path: '/watch/:id', name: 'watch', component: WatchView },
    { path: '/person/:id', name: 'person', component: PersonView },
    { path: '/library', name: 'library', component: LibraryView },
    { path: '/:pathMatch(.*)*', redirect: '/' },
  ],
})
