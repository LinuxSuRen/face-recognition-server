import {createApp} from 'vue'
import {createRouter, createWebHistory} from 'vue-router'
import App from './App.vue'
import FacesView from './views/FacesView.vue'
import LiveView from './views/LiveView.vue'
import LoginView from './views/LoginView.vue'
import AdminView from './views/AdminView.vue'
import MeView from './views/MeView.vue'
import GuardView from './views/GuardView.vue'
import DevicesView from './views/DevicesView.vue'
import ModelsView from './views/ModelsView.vue'
import './style.css'

const router = createRouter({
  history: createWebHistory(),
  routes: [
    {path: '/', redirect: '/faces'},
    {path: '/faces', component: FacesView},
    {path: '/live', component: LiveView},
    {path: '/login', component: LoginView},
    {path: '/admin', component: AdminView},
    {path: '/me', component: MeView},
    {path: '/guard', component: GuardView},
    {path: '/devices', component: DevicesView},
    {path: '/models', component: ModelsView},
  ],
})

createApp(App).use(router).mount('#app')
