// The combined production build keeps the existing product homepage.
import { redirect } from 'next/navigation';
import { docsRoute } from '@/lib/shared';

export default function Home() {
  redirect(docsRoute);
}
