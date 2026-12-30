import {
  FaBlog,
  FaBook,
  FaStar,
  FaLaptopCode,
  FaBalanceScale,
} from 'react-icons/fa';
import {SiMiro} from 'react-icons/si';
import {
  generateMenuColumn,
  // generateFeaturedCard,
  generateMegaMenu,
  generateHelpSection,
} from './menu.js';

// Generate the HTML string for the "Resources" mega-menu (3 columns, the last
// being a GrowthBook-style featured "Explore" card).
export function generateResourcesDropdownHTML() {
  const columns = [
    {
      title: 'Resources',
      items: [
        {label: 'Blog', href: '/blog', icon: FaBlog},
        {label: 'Documentation', href: '/docs', icon: FaBook},
        {
          label: 'Best Practices',
          href: '/blog/feature-flag-best-practice',
          icon: FaStar,
        },
      ],
    },
    {
      title: 'Compare',
      items: [
        {
          label: 'Why GO Feature Flag',
          href: '/product/why_go_feature_flag',
          icon: FaLaptopCode,
        },
        {
          label: 'GO Feature Flag vs Others',
          href: '/blog/best-opensource-feature-flag-tools',
          icon: FaBalanceScale,
        },
      ],
    },
  ];

  const columnsHtml = columns
    .map((column, index) =>
      generateMenuColumn({...column, withDivider: index > 0})
    )
    .join('');

  const helpHtml = generateHelpSection({
    title: 'Case studies',
    cards: [
      {
        title: 'Miro',
        description: 'How Miro Ships Features Safely with GO Feature Flag.',
        href: '/blog/miro-go-feature-flag',
        icon: SiMiro,
      },
      {
        title: 'DataGalaxy',
        description:
          'How OpenFeature and GO Feature Flag Rebuilt Trust Between Teams.',
        href: '/blog/datagalaxy-go-feature-flag-case-study',
        // Mask the icon color with the symbol at the left of the wordmark.
        iconSvg: `<svg width="28" height="28" viewBox="0 0 124 120" aria-hidden="true">
          <rect width="124" height="120" fill="currentColor" mask="url(/img/using-it/datagalaxy.png)" />
        </svg>`,
      },
    ],
    footerLink: {
      label: 'Read all case studies',
      href: '/blog?category=case-study',
    },
  });

  // const featuredHtml = generateFeaturedCard({
  //   columnTitle: 'Explore',
  //   title: 'How to migrate <br />from Launch Darkly <br />to GO Feature Flag',
  //   href: '/resources/migrate-from-launchdarkly',
  // });

  return generateMegaMenu(columnsHtml /*+ featuredHtml*/, helpHtml);
}
