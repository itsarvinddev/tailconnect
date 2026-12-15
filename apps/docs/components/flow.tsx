import {
  ArrowRight,
  BookOpen,
  ChartNoAxesColumn,
  ChartSpline,
  CircleCheck,
  CodeXml,
  File,
  Laptop,
  Monitor,
  Network,
  Search,
  UserRound,
  Video,
  Volume2,
} from 'lucide-react';
import { flows } from '@/lib/flows';

const icons = {
  screen: Monitor,
  laptop: Laptop,
  camera: Video,
  network: Network,
  file: File,
  check: CircleCheck,
  person: UserRound,
  audio: Volume2,
  search: Search,
  chart: ChartSpline,
  book: BookOpen,
  code: CodeXml,
};

export function FlowFigure({ url }: { url: string }) {
  const flow = flows[url];
  if (!flow) return null;
  return (
    <figure className="flow-figure">
      <figcaption>
        <ChartNoAxesColumn size={16} aria-hidden />
        {flow.title}
      </figcaption>
      <ol>
        {flow.steps.map(([key, title, detail], i) => {
          const Icon = icons[key];
          return (
            <li key={detail}>
              <div className="flow-symbol" aria-hidden>
                <span>
                  <Icon size={21} strokeWidth={1.8} />
                </span>
                {i < flow.steps.length - 1 && (
                  <div className="flow-rail">
                    <ArrowRight size={15} />
                  </div>
                )}
              </div>
              <div>
                <strong>{title}</strong>
                <p>{detail}</p>
              </div>
            </li>
          );
        })}
      </ol>
    </figure>
  );
}
