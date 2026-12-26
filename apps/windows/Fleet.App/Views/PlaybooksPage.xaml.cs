// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.ComponentModel;
using Fleet.App.Controls;
using Microsoft.UI.Xaml.Navigation;
using Microsoft.UI.Xaml.Shapes;
using Microsoft.Windows.Storage.Pickers;

namespace Fleet.App.Views;

/// <summary>All playbooks as cards: Fleet's own, which work at once, and those of Ansible.</summary>
public sealed partial class PlaybooksPage : Page
{
    private readonly MainWindow main = MainWindow.Current;
    private const string Asks = "Waits for your answer";
    private bool filling;

    public PlaybooksPage() => InitializeComponent();

    private AppModel Model => main.Model;
    /// <summary>A fleet from before Fleet's own playbooks has only those of Ansible.</summary>
    private bool IsFleet => Model.Books.IsThere && main.Preferences.Playbooks != "ansible";
    private PlaybookModel Shown => IsFleet ? Model.Books : Model.Playbooks;

    protected override void OnNavigatedTo(NavigationEventArgs args)
    {
        Model.Playbooks.PropertyChanged += Changed;
        Model.Books.PropertyChanged += Changed;
        Model.PropertyChanged += Changed;
        ActualThemeChanged += (_, _) => Show();
        filling = true;
        Side.SelectedItem = Side.Items[IsFleet ? 0 : 1];
        filling = false;
        Show();
        // Installed or changed outside of the app, or servers were added.
        if (Model.Client is not null && Model.Playbooks.IsThere) Model.Attempt(() => Model.Playbooks.Refresh(["ansible.status"]));
    }

    protected override void OnNavigatedFrom(NavigationEventArgs args)
    {
        Model.Playbooks.PropertyChanged -= Changed;
        Model.Books.PropertyChanged -= Changed;
        Model.PropertyChanged -= Changed;
    }

    private void Changed(object? sender, PropertyChangedEventArgs args) { if (sender == Shown || args.PropertyName is nameof(AppModel.Hello)) Show(); }

    private void ChooseSide(SelectorBar sender, SelectorBarSelectionChangedEventArgs args)
    {
        if (filling || sender.SelectedItem is not { Tag: string side }) return;
        main.Preferences.Playbooks = side;
        main.Preferences.Save();
        Show();
    }

    private void Show()
    {
        Sides.Visibility = Model.Books.IsThere ? Visibility.Visible : Visibility.Collapsed;
        Trademark.Visibility = IsFleet ? Visibility.Collapsed : Visibility.Visible;
        var status = Model.IsDemo || IsFleet ? null : Model.Playbooks.Status;
        var known = Shown.IsThere;
        var empty = !IsFleet && !Shown.Library.Playbooks.Any();
        var usable = known && status is null or { Ready: true } && !empty;
        Books.Visibility = FolderButton.Visibility = usable ? Visibility.Visible : Visibility.Collapsed;
        Before.Visibility = usable || !known ? Visibility.Collapsed : Visibility.Visible;

        if (!known) Header.Say(("Playbooks need a newer Fleet", "Update the Fleet controller on this PC, and they show up here."));
        else if (status is { Supported: false }) Header.Say(("Playbooks", "Ansible, which does the work here, needs Linux or a Mac."));
        else if (status is { Ready: false }) Header.Say(("Playbooks", "Fleet brings the servers, the connection and your rules. Ansible does the work."));
        else if (empty) Header.Say(("Playbooks", "Choose the folder your Ansible playbooks are in. They stay where they are, and as they are."));
        else Header.Say(("Playbooks", IsFleet ? "Work that you do once here, on as many servers as you like." : "Your Ansible playbooks, on the servers of this fleet."));
        Instead.Visibility = status is { Supported: false } ? Visibility.Visible : Visibility.Collapsed;
        ShowChecks(status is { Ready: false, Supported: true } ? status : null);
        ChooseFolder.Visibility = known && empty && status is null or { Ready: true } ? Visibility.Visible : Visibility.Collapsed;
        if (usable) ShowBooks();
    }

    // The cards

    private void ShowBooks()
    {
        Books.Children.Clear();
        var isFirst = true;
        foreach (var folder in Shown.Library.Folders)
        {
            // One folder needs no name, least of all "My playbooks".
            if (Shown.Library.Folders.Count > 1)
            {
                var title = new SectionTitle { Title = folder.Name, More = folder.Own ? "" : folder.Path, Margin = isFirst ? new Thickness(0, 0, 0, 22) : (Thickness)Application.Current.Resources["SpaceHeading"], Link = folder.Own ? "" : "Take off the list" };
                title.Followed += () => Shown.RemoveFolder(folder.Path);
                Books.Children.Add(title);
            }
            isFirst = false;
            if (!string.IsNullOrEmpty(folder.Error)) Books.Children.Add(new TextBlock { Text = folder.Error, Style = Paint.Style("ReadingAlarm"), Margin = new Thickness(0, 0, 0, 18) });
            var cards = new TilePanel { Narrowest = 290, Most = 3, Gap = 24 };
            foreach (var book in folder.Playbooks) cards.Children.Add(Card(book));
            if (folder.Own) cards.Children.Add(NewCard());
            Books.Children.Add(cards);
        }
    }

    private Button Card(Ansible.Playbook book)
    {
        var signs = new StackPanel { Orientation = Orientation.Horizontal, Spacing = 8 };
        foreach (var kind in book.Kinds.Count > 0 ? book.Kinds.Take(5) : ["playbook"]) signs.Children.Add(new KindSign { Kind = kind });
        var (last, isBad) = How(book);
        var asks = last == Asks;
        var about = new TextBlock { Text = book.About.Length > 0 ? book.About : About(book), Style = Paint.Style("Reading"), MaxLines = 3, LineHeight = 23, TextTrimming = TextTrimming.CharacterEllipsis, Margin = new Thickness(0, 7, 0, 0) };
        var end = new TextBlock { Text = last, Style = Paint.Style(isBad ? "QuietAlarm" : "Quiet") };
        if (asks) (end.Foreground, end.FontWeight) = (Paint.Brush("InkAccent", ActualTheme), Microsoft.UI.Text.FontWeights.SemiBold);
        var title = new TextBlock { Text = book.Heading, Style = Paint.Style("CardTitle"), Margin = new Thickness(0, 22, 0, 0), MaxLines = 2, TextTrimming = TextTrimming.CharacterEllipsis };
        Grid.SetRow(title, 1);
        Grid.SetRow(about, 2);
        Grid.SetRow(end, 3);
        var card = CardButton(new Grid
        {
            RowDefinitions = { new RowDefinition { Height = GridLength.Auto }, new RowDefinition { Height = GridLength.Auto }, new RowDefinition(), new RowDefinition { Height = GridLength.Auto } },
            Children = { signs, title, about, end },
        });
        AutomationProperties.SetName(card, $"{book.Heading}. {about.Text} {last}");
        card.Click += (_, _) => main.OpenBook(Shown, book.Path);
        Tiles.Settle(card);
        return card;
    }

    private static string About(Ansible.Playbook book)
    {
        List<string> hosts = [.. book.Plays.Select(p => p.Hosts).Where(h => h.Length > 0).Distinct().Order(StringComparer.Ordinal)];
        return hosts.Count > 0 ? $"Written for {string.Join(", ", hosts)}" : book.Steps > 0 ? book.Steps == 1 ? "One step" : $"{book.Steps} steps" : "";
    }

    /// <summary>How it went last, or what is with it now.</summary>
    private (string Words, bool IsBad) How(Ansible.Playbook book)
    {
        if (!string.IsNullOrEmpty(book.Error)) return (book.Error, true);
        if (IsFleet && Model.Books.IsChanged(book.Path)) return ("You have changes that are not saved", false);
        if (Shown is BookModel own && own.Questions.Any(q => q.Playbook == book.Path)) return (Asks, false);
        if (book.LastRun is not { } last) return ("Not run yet", false);
        var ago = Wording.Ago(last.CreatedAt, Model.Now);
        return last.State switch { "failed" or "error" => ($"Failed {ago}", true), "running" or "waiting" or "asking" => ("Runs now", false), _ => ($"{(last.Check ? "Tried" : "Ran")} {ago}", false) };
    }

    private static Button CardButton(UIElement content)
    {
        var card = new Button { Content = content, Style = Paint.Style("TileButton"), Height = (double)Application.Current.Resources["BookHeight"], CornerRadius = (CornerRadius)Application.Current.Resources["BookCorner"], Padding = (Thickness)Application.Current.Resources["PadCard"] };
        card.PointerEntered += (_, _) => Tiles.Lift(card, true);
        card.PointerExited += (_, _) => Tiles.Lift(card, false);
        return card;
    }

    private Grid NewCard()
    {
        var card = CardButton(new StackPanel
        {
            HorizontalAlignment = HorizontalAlignment.Center, VerticalAlignment = VerticalAlignment.Center, Spacing = 14,
            Children = { new FontIcon { Glyph = "\uE710", FontSize = 26, Foreground = Paint.Brush("InkText2", ActualTheme) }, new TextBlock { Text = "New playbook", Style = Paint.Style("Name"), FontSize = 18, Foreground = Paint.Brush("InkText2", ActualTheme) } },
        });
        (card.Background, card.BorderBrush) = (new Microsoft.UI.Xaml.Media.SolidColorBrush(Microsoft.UI.Colors.Transparent), new Microsoft.UI.Xaml.Media.SolidColorBrush(Microsoft.UI.Colors.Transparent));
        AutomationProperties.SetName(card, "New playbook");
        card.Flyout = Starters();
        var corner = card.CornerRadius.TopLeft;
        return new Grid { Children = { new Rectangle { RadiusX = corner, RadiusY = corner, Stroke = Paint.Brush("InkText3", ActualTheme), Opacity = Paint.HighContrast ? 1 : 0.5, StrokeThickness = 1.5, StrokeDashArray = [3.5, 3], IsHitTestVisible = false }, card } };
    }

    /// <summary>What a new playbook can begin as.</summary>
    private Flyout Starters()
    {
        var list = new StackPanel { Width = 420, Spacing = 2 };
        var look = new Style(typeof(FlyoutPresenter)) { BasedOn = Paint.Style("DefaultFlyoutPresenterStyle") };
        look.Setters.Add(new Setter(Control.PaddingProperty, new Thickness(10)));
        look.Setters.Add(new Setter(FrameworkElement.MaxWidthProperty, 460.0));
        var flyout = new Flyout { Content = list, FlyoutPresenterStyle = look, Placement = Microsoft.UI.Xaml.Controls.Primitives.FlyoutPlacementMode.Top };
        void Add(string title, string about, Action action)
        {
            var row = new Button
            {
                Style = Paint.Style("QuietButton"), HorizontalAlignment = HorizontalAlignment.Stretch, HorizontalContentAlignment = HorizontalAlignment.Stretch, Padding = new Thickness(16, 12, 16, 14),
                Content = new StackPanel { Spacing = 2, Children = { new TextBlock { Text = title, Style = Paint.Style("RowName") }, new TextBlock { Text = about, Style = Paint.Style("Reading") } } },
            };
            AutomationProperties.SetName(row, $"{title}. {about}");
            row.Click += (_, _) => { flyout.Hide(); action(); };
            list.Children.Add(row);
        }
        foreach (var starter in Model.Books.Starters) Add(starter.Title, starter.About, () => Create(starter.Title, starter.Id));
        Add("An empty one", "You add the steps yourself.", async () => { if (await main.Ask("What should it be called?", "", "Create") is { } name) Create(name, ""); });
        return flyout;
    }

    private void Create(string title, string from)
    {
        Model.Books.Create(title, from);
        main.ShowBook(Model.Books);
    }

    // Before Ansible can work

    /// <summary>What is missing before a playbook can run.</summary>
    private void ShowChecks(Ansible.Status? status)
    {
        Checks.Children.Clear();
        var installing = status?.Install.State == "running";
        (Installing.Visibility, Checks.Visibility) = installing ? (Visibility.Visible, Visibility.Collapsed) : (Visibility.Collapsed, status is null ? Visibility.Collapsed : Visibility.Visible);
        Offer.Visibility = status is { Supported: true, Installable: true } && !installing ? Visibility.Visible : Visibility.Collapsed;
        if (status is null) return;
        if (installing)
        {
            // About as many lines as the installation prints.
            InstallBar.Value = Math.Min(0.96, status.Install.Log.Count / 34.0);
            InstallDetails.Children.Clear();
            if (status.Install.Log.Count > 0) InstallDetails.Children.Add(ServerMenu.Details(string.Join('\n', status.Install.Log)));
            return;
        }
        foreach (var check in status.Checks)
        {
            var (title, more) = check.Words(status.Installable);
            Checks.Children.Add(Line(check.Ok ? Health.Ok : Health.Pending, title, more));
        }
        if (status.Install.Error is { Length: > 0 } error) Checks.Children.Add(Line(Health.Attention, "The installation did not work", error));
    }

    private static Grid Line(Health health, string text, string? more)
    {
        var words = new StackPanel { Spacing = 2, MaxWidth = 620, Children = { new TextBlock { Text = text, Style = Paint.Style("RowName"), TextWrapping = TextWrapping.Wrap } } };
        if (!string.IsNullOrEmpty(more)) words.Children.Add(new TextBlock { Text = more, Style = Paint.Style("Reading"), IsTextSelectionEnabled = true });
        Grid.SetColumn(words, 1);
        return new Grid { ColumnSpacing = 20, ColumnDefinitions = { new ColumnDefinition { Width = GridLength.Auto }, new ColumnDefinition() }, Children = { new Light { Health = health, VerticalAlignment = VerticalAlignment.Top, Margin = new Thickness(0, 9, 0, 0) }, words } };
    }

    private void Install(object sender, RoutedEventArgs args) => Model.Playbooks.Install();
    private async void AboutLinux(object sender, RoutedEventArgs args) => await Windows.System.Launcher.LaunchUriAsync(new Uri("https://learn.microsoft.com/windows/wsl/about"));

    private async void AddFolder(object sender, RoutedEventArgs args)
    {
        if (await new FolderPicker(main.AppWindow.Id) { CommitButtonText = "Choose" }.PickSingleFolderAsync() is { Path: var folder }) Shown.AddFolder(folder);
    }
}
